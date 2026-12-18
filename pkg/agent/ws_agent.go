package agent

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"
	"k8s.io/client-go/rest"

	"github.com/bytestrix/InfraCanvas/internal/models"
	"github.com/bytestrix/InfraCanvas/pkg/actions"
	"github.com/bytestrix/InfraCanvas/pkg/orchestrator"
	"github.com/bytestrix/InfraCanvas/pkg/output"
)

// WSConfig is the configuration for the WebSocket agent (infracanvas start).
type WSConfig struct {
	BackendURL      string   // e.g. "ws://localhost:8080" or "wss://api.infracanvas.dev"
	AuthToken       string   // shared secret; must match INFRACANVAS_TOKEN on the server
	Scope           []string // ["host","docker","kubernetes"]
	RefreshSeconds  int      // how often to re-discover and send diffs (default 30)
	TLSInsecure     bool
	EnableRedaction bool
	// AutoDiscoverLocalKubeconfig controls whether local kubeconfig contexts are
	// auto-discovered when in-cluster config is unavailable.
	AutoDiscoverLocalKubeconfig bool
	// QuietPairBanner suppresses the "Pair code: …" stdout banner. Used when
	// the agent runs in-process under `infracanvas serve`, where pair codes
	// are irrelevant (local auto-pair).
	QuietPairBanner bool

	// KubeConfig, when set, makes this a Clusters virtual agent: discovery and
	// actions run against this explicit cluster (an uploaded kubeconfig)
	// instead of the local host's own kubeconfig/in-cluster access. Scope is
	// forced to ["kubernetes"] — host/docker/lxd discovery never applies here.
	KubeConfig *rest.Config
	// MachineIDOverride, when set, is used instead of the local machine-id
	// file. Clusters virtual agents use a per-cluster stable ID so the relay
	// can resume their session across restarts, same as a real VM agent.
	MachineIDOverride string
	// ResumeSecret and OnResumeSecret let a MachineIDOverride agent keep its
	// session's resume secret across agent restarts within one process. A
	// real VM agent persists the secret to disk; a Clusters virtual agent
	// doesn't, and without this a restarted agent reconnects with no secret
	// and the relay rejects it as a hijack attempt.
	ResumeSecret   string
	OnResumeSecret func(secret string)

	// HostnameOverride, when set, is sent as HELLO's hostname instead of
	// os.Hostname(). Clusters virtual agents run in-process on the machine
	// running `infracanvas serve`, so os.Hostname() reports that machine's
	// own hostname, not anything about the cluster being connected — every
	// cluster ends up labeled with the same wrong, identical name in the UI.
	// Set this to the cluster's name/context so it displays correctly.
	HostnameOverride string

	// OnDiscoveryResult, if set, is called after every discovery attempt with
	// the resulting error (nil on success). The WS session itself stays
	// connected either way — a transient discovery failure shouldn't drop a
	// real VM agent's connection — but callers that need to know whether
	// discovery is actually succeeding (Clusters: the WS handshake can
	// succeed with an unreachable/misconfigured API server, since it never
	// touches the cluster) can use this to surface real connectivity health
	// instead of just "the socket is open." Unset by default; a nil callback
	// is a no-op, so this changes nothing for existing callers.
	OnDiscoveryResult func(err error)
}

// DefaultWSConfig returns sensible defaults.
func DefaultWSConfig() *WSConfig {
	return &WSConfig{
		BackendURL:                  "ws://localhost:8080",
		Scope:                       []string{"host", "docker"},
		RefreshSeconds:              30,
		EnableRedaction:             true,
		AutoDiscoverLocalKubeconfig: true,
	}
}

// wsEnvelope matches the server's wire format.
type wsEnvelope struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// GraphDiff is the incremental update payload sent to the browser.
type GraphDiff struct {
	Timestamp      string             `json:"timestamp"`
	AddedNodes     []output.GraphNode `json:"addedNodes"`
	ModifiedNodes  []output.GraphNode `json:"modifiedNodes"`
	RemovedNodeIds []string           `json:"removedNodeIds"`
	AddedEdges     []output.GraphEdge `json:"addedEdges"`
	RemovedEdgeIds []string           `json:"removedEdgeIds"`
}

// execSession holds state for an active interactive exec session.
// Exactly one of dockerSess, ptmx, or k8sSess will be non-nil.
type execSession struct {
	dockerSess *actions.ExecSession    // Docker exec (container terminal)
	lxd        bool                    // dockerSess is an LXD/Incus exec session
	ptmx       *os.File                // host PTY (VM terminal)
	k8sSess    *actions.K8sExecSession // Kubernetes pod exec
	cancel     context.CancelFunc
}

// WSAgent manages the WebSocket connection to the backend and streams graph data.
type WSAgent struct {
	cfg            *WSConfig
	orch           *orchestrator.Orchestrator
	actionExecutor *actions.ActionExecutor
	conn           *websocket.Conn
	connMu         sync.Mutex
	lastGraph      *output.GraphOutput
	lastGraphMu    sync.RWMutex
	discoverMu     sync.Mutex // one discovery pass at a time
	execSessions   sync.Map   // sessionID → *execSession
	pfSessions     sync.Map   // key (ns/pod:local) → *actions.PortForwardSession

	// resumeSecret proves ownership of this agent's MachineID on reconnect —
	// required since the shared hub join token alone doesn't distinguish one
	// machine from another. Loaded from disk at startup for a real VM agent
	// (persists across process restarts, e.g. a reboot); in-memory only for
	// Clusters virtual agents (MachineIDOverride set), which only ever
	// reconnect within one server process's lifetime anyway.
	resumeSecretMu sync.Mutex
	resumeSecret   string
}

// NewWSAgent creates a new WebSocket agent.
func NewWSAgent(cfg *WSConfig) (*WSAgent, error) {
	if cfg.BackendURL == "" {
		return nil, fmt.Errorf("BackendURL is required")
	}
	if cfg.RefreshSeconds < 5 {
		cfg.RefreshSeconds = 5
	}

	agentResumeSecret := cfg.ResumeSecret
	if cfg.MachineIDOverride == "" {
		agentResumeSecret = loadResumeSecret()
	}

	if cfg.KubeConfig != nil {
		// Clusters virtual agent: kubernetes-only, against an explicit cluster.
		cfg.Scope = []string{"kubernetes"}

		orch, err := orchestrator.NewKubernetesOnlyOrchestrator(cfg.EnableRedaction, cfg.KubeConfig)
		if err != nil {
			return nil, fmt.Errorf("kubernetes orchestrator: %w", err)
		}
		k8sExec, err := actions.NewKubernetesExecutorFromConfig(cfg.KubeConfig)
		if err != nil {
			return nil, fmt.Errorf("kubernetes executor: %w", err)
		}
		return &WSAgent{
			cfg:            cfg,
			orch:           orch,
			actionExecutor: actions.NewActionExecutorForKubernetes(k8sExec),
			resumeSecret:   agentResumeSecret,
		}, nil
	}

	if len(cfg.Scope) == 0 {
		cfg.Scope = []string{"host", "docker"}
	}

	orch := orchestrator.NewOrchestratorWithLocalKubeconfigAutoDiscovery(cfg.EnableRedaction, cfg.AutoDiscoverLocalKubeconfig)

	executor, err := actions.NewActionExecutorWithLocalKubeconfigAutoDiscovery(cfg.AutoDiscoverLocalKubeconfig)
	if err != nil {
		log.Printf("[agent] Warning: action executor init failed: %v", err)
	}

	return &WSAgent{
		cfg:            cfg,
		orch:           orch,
		actionExecutor: executor,
		resumeSecret:   agentResumeSecret,
	}, nil
}

func (a *WSAgent) getResumeSecret() string {
	a.resumeSecretMu.Lock()
	defer a.resumeSecretMu.Unlock()
	return a.resumeSecret
}

// setResumeSecret stores a newly issued secret and persists it to disk for
// a real VM agent (MachineIDOverride unset) so it survives process restarts.
func (a *WSAgent) setResumeSecret(secret string) {
	a.resumeSecretMu.Lock()
	a.resumeSecret = secret
	a.resumeSecretMu.Unlock()
	if a.cfg.MachineIDOverride == "" {
		saveResumeSecret(secret)
	}
	if a.cfg.OnResumeSecret != nil {
		a.cfg.OnResumeSecret(secret)
	}
}

// Run connects to the backend, prints the pair code, and streams graph data
// until the context is cancelled or a signal is received.
func (a *WSAgent) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Graceful shutdown on signals.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		select {
		case <-sigCh:
			log.Println("Signal received, shutting down...")
			cancel()
		case <-ctx.Done():
		}
	}()

	// Connect with retry.
	if err := a.connectWithRetry(ctx); err != nil {
		return err
	}
	defer a.disconnect()

	// Send HELLO.
	hostname, _ := os.Hostname()
	if a.cfg.HostnameOverride != "" {
		hostname = a.cfg.HostnameOverride
	}
	machineID := a.cfg.MachineIDOverride
	if machineID == "" {
		machineID = MachineID()
	}
	if err := a.send("HELLO", map[string]interface{}{
		"hostname":     hostname,
		"scope":        a.cfg.Scope,
		"version":      "1.0.0",
		"machineId":    machineID,
		"resumeSecret": a.getResumeSecret(),
	}); err != nil {
		return fmt.Errorf("failed to send HELLO: %w", err)
	}

	// Wait for PAIR_CODE from server, run commands concurrently.
	commandCh := make(chan wsEnvelope, 16)
	go a.readLoop(ctx, commandCh)

	// Block until we get the pair code.
	pairCode, err := a.waitForPairCode(ctx, commandCh)
	if err != nil {
		return err
	}

	// Print pairing instructions (skip in serve-mode where it's noise).
	if !a.cfg.QuietPairBanner {
		printPairBanner(pairCode)
	}

	// Run the first full snapshot.
	snap, graph, err := a.collectAndFormatGraph(ctx)
	if a.cfg.OnDiscoveryResult != nil {
		a.cfg.OnDiscoveryResult(discoveryResult(snap, err))
	}
	if err != nil {
		log.Printf("initial discovery error: %v", err)
		a.sendDiscoveryError(err)
	} else {
		if err := a.sendSnapshot(graph); err != nil {
			log.Printf("failed to send initial snapshot: %v", err)
		}
		a.setLastGraph(snap, graph)
	}

	// Periodic discovery runs in its own goroutine. A pass takes seconds
	// (docker, /proc, remote API servers), and running it in the select loop
	// below stalled command handling for that long: terminal keystrokes
	// queued up and then arrived all at once.
	go a.refreshLoop(ctx)

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	inputs := newExecInputQueues(a)
	defer inputs.closeAll()

	for {
		select {
		case <-ctx.Done():
			return nil

		case <-heartbeat.C:
			_ = a.send("HEARTBEAT", map[string]string{
				"timestamp": time.Now().UTC().Format(time.RFC3339),
			})

		case env := <-commandCh:
			switch env.Type {
			case "EXEC_INPUT":
				inputs.enqueue(env.Data)
			case "EXEC_END":
				inputs.close(env.Data)
				a.handleServerCommand(ctx, env)
			default:
				a.handleServerCommand(ctx, env)
			}
		}
	}
}

// refreshLoop runs discovery every RefreshSeconds and sends the result as a
// diff (or as a snapshot if browsers haven't had one yet).
func (a *WSAgent) refreshLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(a.cfg.RefreshSeconds) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-ticker.C:
			snap, graph, err := a.collectAndFormatGraph(ctx)
			if a.cfg.OnDiscoveryResult != nil {
				a.cfg.OnDiscoveryResult(discoveryResult(snap, err))
			}
			if err != nil {
				log.Printf("discovery error: %v", err)
				if !a.hasLastGraph() {
					a.sendDiscoveryError(err)
				}
				continue
			}
			if !a.hasLastGraph() {
				// The first pass failed, so browsers never got a snapshot and
				// a diff would have nothing to apply to.
				if err := a.sendSnapshot(graph); err != nil {
					log.Printf("failed to send snapshot: %v", err)
				}
			} else if diff := a.computeDiff(graph); diff != nil {
				if err := a.sendDiff(diff); err != nil {
					log.Printf("failed to send diff: %v", err)
				}
			}
			a.setLastGraph(snap, graph)
		}
	}
}

// ── connection management ─────────────────────────────────────────────────────

func (a *WSAgent) connectWithRetry(ctx context.Context) error {
	wsURL := toWSURL(a.cfg.BackendURL, "/ws/agent")

	backoff := 2 * time.Second
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		log.Printf("Connecting to %s (attempt %d)...", wsURL, attempt)
		dialer := websocket.Dialer{
			HandshakeTimeout: 10 * time.Second,
		}
		header := make(map[string][]string)
		header["User-Agent"] = []string{"infracanvas-agent/1.0"}
		if a.cfg.AuthToken != "" {
			header["Authorization"] = []string{"Bearer " + a.cfg.AuthToken}
		}
		conn, _, err := dialer.DialContext(ctx, wsURL, header)
		if err == nil {
			a.connMu.Lock()
			a.conn = conn
			a.connMu.Unlock()
			log.Printf("Connected to backend")
			return nil
		}

		log.Printf("Connection failed: %v (retry in %s)", err, backoff)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
			if backoff < 60*time.Second {
				backoff *= 2
			}
		}
	}
}

func (a *WSAgent) disconnect() {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if a.conn != nil {
		_ = a.conn.WriteMessage(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		a.conn.Close()
		a.conn = nil
	}
}

// ── messaging ─────────────────────────────────────────────────────────────────

func (a *WSAgent) send(msgType string, data interface{}) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	env := wsEnvelope{Type: msgType, Data: payload}
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if a.conn == nil {
		return fmt.Errorf("not connected")
	}
	return a.conn.WriteJSON(env)
}

func (a *WSAgent) sendRaw(data []byte) error {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if a.conn == nil {
		return fmt.Errorf("not connected")
	}
	return a.conn.WriteMessage(websocket.TextMessage, data)
}

func (a *WSAgent) readLoop(ctx context.Context, out chan<- wsEnvelope) {
	for {
		a.connMu.Lock()
		conn := a.conn
		a.connMu.Unlock()
		if conn == nil {
			return
		}

		_, raw, err := conn.ReadMessage()
		if err != nil {
			select {
			case <-ctx.Done():
			default:
				log.Printf("read error: %v", err)
			}
			return
		}

		var env wsEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			continue
		}
		select {
		case out <- env:
		case <-ctx.Done():
			return
		}
	}
}

func (a *WSAgent) waitForPairCode(ctx context.Context, ch <-chan wsEnvelope) (string, error) {
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timeout.C:
			return "", fmt.Errorf("timed out waiting for pair code from server")
		case env := <-ch:
			if env.Type == "PAIR_CODE" {
				var d struct {
					Code         string `json:"code"`
					ResumeSecret string `json:"resumeSecret"`
				}
				if err := json.Unmarshal(env.Data, &d); err == nil && d.Code != "" {
					if d.ResumeSecret != "" {
						a.setResumeSecret(d.ResumeSecret)
					}
					return d.Code, nil
				}
			}
		}
	}
}

func (a *WSAgent) handleServerCommand(ctx context.Context, env wsEnvelope) {
	switch env.Type {
	case "PAIRED":
		var d struct {
			BrowserCount int `json:"browserCount"`
		}
		_ = json.Unmarshal(env.Data, &d)
		log.Printf("Browser connected (%d total)", d.BrowserCount)

		// Re-send full snapshot immediately to the new browser.
		a.lastGraphMu.RLock()
		last := a.lastGraph
		a.lastGraphMu.RUnlock()
		if last != nil {
			go func() {
				raw, err := marshalEnvelope("GRAPH_SNAPSHOT", last)
				if err == nil {
					_ = a.sendRaw(raw)
				}
			}()
		}

	case "COMMAND":
		var d struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(env.Data, &d)
		log.Printf("Command from backend: %s", d.Action)
		if d.Action == "refresh" {
			go func() {
				_, graph, err := a.collectAndFormatGraph(ctx)
				if err != nil {
					log.Printf("refresh error: %v", err)
					return
				}
				_ = a.sendSnapshot(graph)
				a.lastGraphMu.Lock()
				a.lastGraph = graph
				a.lastGraphMu.Unlock()
			}()
		}

	case "ACTION_REQUEST":
		go a.handleActionRequest(ctx, env.Data)

	case "EXEC_START":
		go a.handleExecStart(ctx, env.Data)

	case "EXEC_INPUT":
		go a.handleExecInput(env.Data)

	case "EXEC_RESIZE":
		go a.handleExecResize(env.Data)

	case "EXEC_END":
		go a.handleExecEnd(env.Data)
	}
}

// ── discovery & graph ─────────────────────────────────────────────────────────

// discoveryResult folds a snapshot's per-layer Metadata.Errors into the
// top-level error OnDiscoveryResult sees. Discover() intentionally never
// fails the whole call just because one scoped layer errored — a real VM
// agent with scope=[host,docker,kubernetes] should still ship the two
// layers that worked — so a passing top-level err here is not proof
// discovery actually succeeded. For a Clusters virtual agent, scope is
// always exactly ["kubernetes"]: any entry in Metadata.Errors there means
// the cluster is 100% unreachable, not "partially degraded", so treat it
// as a failure.
func discoveryResult(snap *models.InfraSnapshot, err error) error {
	if err != nil {
		return err
	}
	if snap != nil && len(snap.Metadata.Errors) > 0 {
		msgs := make([]string, len(snap.Metadata.Errors))
		for i, e := range snap.Metadata.Errors {
			msgs[i] = e.Layer + ": " + e.Message
		}
		return fmt.Errorf("discovery layer errors: %s", strings.Join(msgs, "; "))
	}
	return nil
}

func (a *WSAgent) collectAndFormatGraph(ctx context.Context) (*models.InfraSnapshot, *output.GraphOutput, error) {
	a.discoverMu.Lock()
	defer a.discoverMu.Unlock()
	snap, err := a.orch.Discover(ctx, a.cfg.Scope)
	if err != nil {
		return nil, nil, fmt.Errorf("discovery failed: %w", err)
	}

	formatter := &output.GraphFormatter{FilterNoise: true}
	raw, err := formatter.Format(snap)
	if err != nil {
		return nil, nil, fmt.Errorf("format failed: %w", err)
	}

	var graph output.GraphOutput
	if err := json.Unmarshal(raw, &graph); err != nil {
		return nil, nil, fmt.Errorf("unmarshal failed: %w", err)
	}

	return snap, &graph, nil
}

func (a *WSAgent) hasLastGraph() bool {
	a.lastGraphMu.RLock()
	defer a.lastGraphMu.RUnlock()
	return a.lastGraph != nil
}

// sendDiscoveryError tells browsers why no canvas has arrived yet, so they
// show the error instead of an endless "Discovering infrastructure…".
func (a *WSAgent) sendDiscoveryError(err error) {
	if sendErr := a.send("DISCOVERY_ERROR", map[string]interface{}{
		"message":      err.Error(),
		"retrySeconds": a.cfg.RefreshSeconds,
	}); sendErr != nil {
		log.Printf("failed to send discovery error: %v", sendErr)
	}
}

func (a *WSAgent) sendSnapshot(graph *output.GraphOutput) error {
	raw, err := marshalEnvelope("GRAPH_SNAPSHOT", graph)
	if err != nil {
		return err
	}
	log.Printf("Sending GRAPH_SNAPSHOT (%d nodes, %d edges)", graph.Stats.TotalNodes, graph.Stats.TotalEdges)
	return a.sendRaw(raw)
}

func (a *WSAgent) sendDiff(diff *GraphDiff) error {
	raw, err := marshalEnvelope("GRAPH_DIFF", diff)
	if err != nil {
		return err
	}
	log.Printf("Sending GRAPH_DIFF (+%d -%d nodes, +%d -%d edges)",
		len(diff.AddedNodes), len(diff.RemovedNodeIds),
		len(diff.AddedEdges), len(diff.RemovedEdgeIds))
	return a.sendRaw(raw)
}

func (a *WSAgent) setLastGraph(_ *models.InfraSnapshot, graph *output.GraphOutput) {
	a.lastGraphMu.Lock()
	defer a.lastGraphMu.Unlock()
	a.lastGraph = graph
}

// computeDiff returns a diff between the current graph and the last one,
// or nil if there are no changes.
func (a *WSAgent) computeDiff(current *output.GraphOutput) *GraphDiff {
	a.lastGraphMu.RLock()
	prev := a.lastGraph
	a.lastGraphMu.RUnlock()

	if prev == nil {
		return nil // first run — was sent as GRAPH_SNAPSHOT
	}

	diff := &GraphDiff{
		Timestamp:      time.Now().UTC().Format(time.RFC3339),
		AddedNodes:     []output.GraphNode{},
		ModifiedNodes:  []output.GraphNode{},
		RemovedNodeIds: []string{},
		AddedEdges:     []output.GraphEdge{},
		RemovedEdgeIds: []string{},
	}

	// Index previous nodes and edges.
	prevNodes := make(map[string]output.GraphNode, len(prev.Nodes))
	for _, n := range prev.Nodes {
		prevNodes[n.ID] = n
	}
	prevEdges := make(map[string]output.GraphEdge, len(prev.Edges))
	for _, e := range prev.Edges {
		prevEdges[e.ID] = e
	}

	// Current nodes.
	curNodes := make(map[string]struct{}, len(current.Nodes))
	for _, n := range current.Nodes {
		curNodes[n.ID] = struct{}{}
		if old, exists := prevNodes[n.ID]; !exists {
			diff.AddedNodes = append(diff.AddedNodes, n)
		} else if nodeChanged(old, n) {
			diff.ModifiedNodes = append(diff.ModifiedNodes, n)
		}
	}
	for id := range prevNodes {
		if _, exists := curNodes[id]; !exists {
			diff.RemovedNodeIds = append(diff.RemovedNodeIds, id)
		}
	}

	// Current edges.
	curEdges := make(map[string]struct{}, len(current.Edges))
	for _, e := range current.Edges {
		curEdges[e.ID] = struct{}{}
		if _, exists := prevEdges[e.ID]; !exists {
			diff.AddedEdges = append(diff.AddedEdges, e)
		}
	}
	for id := range prevEdges {
		if _, exists := curEdges[id]; !exists {
			diff.RemovedEdgeIds = append(diff.RemovedEdgeIds, id)
		}
	}

	if len(diff.AddedNodes) == 0 && len(diff.ModifiedNodes) == 0 &&
		len(diff.RemovedNodeIds) == 0 && len(diff.AddedEdges) == 0 &&
		len(diff.RemovedEdgeIds) == 0 {
		return nil // no changes
	}
	return diff
}

func nodeChanged(a, b output.GraphNode) bool {
	return a.Health != b.Health || a.Label != b.Label
}

// ── utilities ─────────────────────────────────────────────────────────────────

// toWSURL converts http(s):// or ws(s):// base URLs to a WebSocket URL with path.
func toWSURL(base, path string) string {
	base = strings.TrimRight(base, "/")
	if strings.HasPrefix(base, "http://") {
		base = "ws://" + base[7:]
	} else if strings.HasPrefix(base, "https://") {
		base = "wss://" + base[8:]
	}
	// Validate it's a proper URL
	u, err := url.Parse(base + path)
	if err != nil {
		return base + path
	}
	return u.String()
}

func marshalEnvelope(msgType string, data interface{}) ([]byte, error) {
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(wsEnvelope{Type: msgType, Data: payload})
}

func printPairBanner(code string) {
	line := strings.Repeat("─", 52)
	fmt.Printf("\n%s\n", line)
	fmt.Printf("  InfraCanvas agent running\n\n")
	fmt.Printf("  Pair code:  %s\n\n", code)
	fmt.Printf("  Open the canvas and enter this code to connect.\n")
	fmt.Printf("%s\n\n", line)
	// Also log it so it's visible in daemon/systemd output.
	log.Printf("Pair code: %s", code)
}

// handleActionRequest processes action execution requests from the browser.
func (a *WSAgent) handleActionRequest(ctx context.Context, data json.RawMessage) {
	var req struct {
		ActionID string `json:"action_id"`
		Type     string `json:"type"`
		Target   struct {
			Layer      string `json:"layer"`
			EntityType string `json:"entity_type"`
			EntityID   string `json:"entity_id"`
			Namespace  string `json:"namespace"`
		} `json:"target"`
		Parameters map[string]string `json:"parameters"`
	}

	if err := json.Unmarshal(data, &req); err != nil {
		log.Printf("[action] unmarshal error: %v", err)
		a.sendActionResult("", false, "Invalid action request", err.Error(), nil)
		return
	}

	log.Printf("[action] %s on %s/%s (layer=%s)", req.Type, req.Target.Namespace, req.Target.EntityID, req.Target.Layer)
	a.sendActionProgress(req.ActionID, "in_progress", 10, "Starting…")

	// Special case: streaming log handlers
	if req.Type == "docker_logs" {
		a.handleDockerLogs(ctx, req.ActionID, req.Target.EntityID, req.Parameters)
		return
	}
	if req.Type == "k8s_logs" {
		a.handleK8sPodLogs(ctx, req.ActionID, req.Target.Namespace, req.Target.EntityID, req.Parameters)
		return
	}
	if req.Type == "host_logs" {
		a.handleHostLogs(ctx, req.ActionID, req.Parameters)
		return
	}
	if req.Type == "k8s_port_forward" {
		a.handlePortForward(ctx, req.ActionID, req.Target.Namespace, req.Target.EntityID, req.Parameters)
		return
	}
	if req.Type == "k8s_stop_port_forward" {
		a.handleStopPortForward(req.ActionID, req.Parameters)
		return
	}

	if a.actionExecutor == nil {
		a.sendActionResult(req.ActionID, false, "Action executor not available", "executor init failed", nil)
		return
	}

	// Map frontend action type → backend ActionType
	actionType, layer := mapFrontendActionType(req.Type)
	if layer != "" {
		req.Target.Layer = layer
	}

	// Normalize entity ID (strip type prefix like "container/", "pod/")
	entityID := normalizeEntityID(req.Target.EntityID)

	action := &actions.Action{
		ID:   req.ActionID,
		Type: actionType,
		Target: actions.ActionTarget{
			Layer:      req.Target.Layer,
			EntityType: req.Target.EntityType,
			EntityID:   entityID,
			Namespace:  req.Target.Namespace,
		},
		Parameters:  req.Parameters,
		RequestedAt: time.Now(),
	}

	a.sendActionProgress(req.ActionID, "in_progress", 50, "Executing…")

	result, err := a.actionExecutor.ExecuteAction(ctx, action)
	if err != nil && result == nil {
		a.sendActionResult(req.ActionID, false, "Execution error", err.Error(), nil)
		a.sendActionProgress(req.ActionID, "failed", 100, "Failed")
		return
	}

	details := map[string]interface{}{
		"action_type": req.Type,
		"target":      req.Target.EntityID,
		"output":      result.Output,
		"duration_ms": result.EndTime.Sub(result.StartTime).Milliseconds(),
	}

	a.sendActionResult(req.ActionID, result.Success, result.Message, result.Error, details)
	status := "success"
	if !result.Success {
		status = "failed"
	}
	a.sendActionProgress(req.ActionID, status, 100, result.Message)
}

// handleDockerLogs fetches container logs and streams them back as LOG_DATA.
func (a *WSAgent) handleDockerLogs(ctx context.Context, requestID, rawEntityID string, params map[string]string) {
	if a.actionExecutor == nil {
		a.sendLogData(requestID, rawEntityID, nil, "action executor not available", true)
		return
	}

	containerID := normalizeEntityID(rawEntityID)
	tail := 200
	if t, ok := params["tail"]; ok {
		if n := atoi(t); n > 0 {
			tail = n
		}
	}

	// Use a short-lived context for the log fetch
	logCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	reader, err := a.actionExecutor.DockerLogs(logCtx, containerID, tail)
	if err != nil {
		a.sendLogData(requestID, rawEntityID, nil, err.Error(), true)
		return
	}
	defer reader.Close()

	var lines []string
	scanner := bufio.NewScanner(reader)
	for scanner.Scan() {
		line := scanner.Text()
		// Docker multiplexes stdout/stderr with an 8-byte header — strip it.
		if len(line) > 8 {
			h := line[0]
			if h == 1 || h == 2 {
				line = line[8:]
			}
		}
		lines = append(lines, line)
		// Send in batches of 50 lines
		if len(lines) >= 50 {
			a.sendLogData(requestID, rawEntityID, lines, "", false)
			lines = lines[:0]
		}
	}
	// Send remaining lines + done signal
	a.sendLogData(requestID, rawEntityID, lines, "", true)
}

// handleK8sPodLogs fetches pod logs and streams them back as LOG_DATA.
func (a *WSAgent) handleK8sPodLogs(ctx context.Context, requestID, namespace, rawPodName string, params map[string]string) {
	if a.actionExecutor == nil {
		a.sendLogData(requestID, rawPodName, nil, "action executor not available", true)
		return
	}

	podName := normalizeEntityID(rawPodName)
	if namespace == "" {
		namespace = "default"
	}
	containerName := params["container"]
	tail := int64(200)
	if t, ok := params["tail"]; ok {
		if n := atoi(t); n > 0 {
			tail = int64(n)
		}
	}

	logCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	pr, pw := io.Pipe()
	go func() {
		err := a.actionExecutor.StreamK8sPodLogs(logCtx, namespace, podName, containerName, tail, pw)
		if err != nil {
			pw.CloseWithError(err)
		} else {
			pw.Close()
		}
	}()

	var lines []string
	scanner := bufio.NewScanner(pr)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
		if len(lines) >= 50 {
			a.sendLogData(requestID, rawPodName, lines, "", false)
			lines = lines[:0]
		}
	}
	if err := scanner.Err(); err != nil {
		a.sendLogData(requestID, rawPodName, lines, err.Error(), true)
		return
	}
	a.sendLogData(requestID, rawPodName, lines, "", true)
}

// handleHostLogs streams journalctl output back as LOG_DATA.
func (a *WSAgent) handleHostLogs(ctx context.Context, requestID string, params map[string]string) {
	unit := params["unit"]
	lines := "200"
	if t := params["tail"]; t != "" {
		lines = t
	}

	logCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	args := []string{"-n", lines, "--no-pager", "--output=short-iso"}
	if unit != "" {
		args = append(args, "-u", unit)
	}

	streamCmd := func(cmd *exec.Cmd) error {
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		var batch []string
		scanner := bufio.NewScanner(pipe)
		for scanner.Scan() {
			batch = append(batch, scanner.Text())
			if len(batch) >= 25 {
				a.sendLogData(requestID, "host", batch, "", false)
				batch = batch[:0]
			}
		}
		a.sendLogData(requestID, "host", batch, "", true)
		_ = cmd.Wait()
		return nil
	}

	if err := streamCmd(exec.CommandContext(logCtx, "journalctl", args...)); err != nil {
		// journalctl not available — fall back to syslog
		if err2 := streamCmd(exec.CommandContext(logCtx, "tail", "-n", lines, "/var/log/syslog")); err2 != nil {
			a.sendLogData(requestID, "host", nil, "journalctl not available and /var/log/syslog unreadable: "+err2.Error(), true)
		}
	}
}

func (a *WSAgent) handlePortForward(ctx context.Context, requestID, namespace, rawPodName string, params map[string]string) {
	if a.actionExecutor == nil {
		a.sendActionResult(requestID, false, "Action executor not available", "executor init failed", nil)
		return
	}
	ke := a.actionExecutor.KubernetesExecutor()
	if ke == nil {
		a.sendActionResult(requestID, false, "Kubernetes not available", "no k8s executor", nil)
		return
	}
	podName := normalizeEntityID(rawPodName)
	if namespace == "" {
		namespace = "default"
	}
	localPort := atoi(params["local_port"])
	remotePort := atoi(params["remote_port"])
	if remotePort == 0 {
		a.sendActionResult(requestID, false, "remote_port is required", "", nil)
		return
	}
	sess, chosenPort, err := ke.StartPortForward(ctx, namespace, podName, localPort, remotePort)
	if err != nil {
		a.sendActionResult(requestID, false, fmt.Sprintf("Port-forward failed: %s", err), err.Error(), nil)
		return
	}
	key := fmt.Sprintf("%s/%s:%d", namespace, podName, remotePort)
	a.pfSessions.Store(key, sess)
	a.sendActionResult(requestID, true, fmt.Sprintf("Port-forward active: localhost:%d → %s/%s:%d", chosenPort, namespace, podName, remotePort), "", map[string]interface{}{
		"local_port":  chosenPort,
		"remote_port": remotePort,
		"pod":         podName,
		"namespace":   namespace,
		"key":         key,
	})
}

func (a *WSAgent) handleStopPortForward(requestID string, params map[string]string) {
	key := params["key"]
	if key == "" {
		a.sendActionResult(requestID, false, "key parameter is required", "", nil)
		return
	}
	val, ok := a.pfSessions.LoadAndDelete(key)
	if !ok {
		a.sendActionResult(requestID, false, fmt.Sprintf("No active port-forward for key %s", key), "", nil)
		return
	}
	actions.StopPortForward(val.(*actions.PortForwardSession))
	a.sendActionResult(requestID, true, fmt.Sprintf("Port-forward %s stopped", key), "", nil)
}

func (a *WSAgent) sendLogData(requestID, containerID string, lines []string, errMsg string, done bool) {
	payload := map[string]interface{}{
		"request_id":   requestID,
		"container_id": containerID,
		"lines":        lines,
		"done":         done,
		"error":        errMsg,
	}
	raw, err := marshalEnvelope("LOG_DATA", payload)
	if err != nil {
		return
	}
	_ = a.sendRaw(raw)
}

// handleExecStart creates an interactive terminal session.
// For layer "host" it spawns a PTY shell on the VM itself.
// For layer "kubernetes" it opens a pod exec via SPDY.
// For layer "docker" (or empty) it runs docker exec inside the container.
// For layer "lxd" it runs LXD/Incus exec inside the container.
func (a *WSAgent) handleExecStart(ctx context.Context, data json.RawMessage) {
	var req struct {
		SessionID   string   `json:"session_id"`
		ContainerID string   `json:"container_id"` // docker layer
		Namespace   string   `json:"namespace"`    // kubernetes layer
		PodName     string   `json:"pod_name"`     // kubernetes layer
		Container   string   `json:"container"`    // kubernetes layer (optional)
		Layer       string   `json:"layer"`        // "host", "docker", "lxd", or "kubernetes"
		Cmd         []string `json:"cmd"`
		Rows        uint     `json:"rows"`
		Cols        uint     `json:"cols"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		log.Printf("[exec] bad EXEC_START: %v", err)
		return
	}
	if req.SessionID == "" {
		return
	}
	if req.Rows == 0 {
		req.Rows = 24
	}
	if req.Cols == 0 {
		req.Cols = 80
	}

	execCtx, cancel := context.WithCancel(ctx)

	switch req.Layer {
	case "host":
		a.startHostExec(execCtx, cancel, req.SessionID, req.Cmd, req.Rows, req.Cols)
	case "kubernetes":
		if req.Namespace == "" {
			req.Namespace = "default"
		}
		a.startK8sExec(execCtx, cancel, req.SessionID, req.Namespace, req.PodName, req.Container, req.Cmd)
	case "lxd":
		a.startLXDExec(execCtx, cancel, req.SessionID, req.ContainerID, req.Cmd, req.Rows, req.Cols)
	default:
		a.startDockerExec(execCtx, cancel, req.SessionID, req.ContainerID, req.Cmd, req.Rows, req.Cols)
	}
}

// startHostExec opens a PTY shell on the host VM.
func (a *WSAgent) startHostExec(ctx context.Context, cancel context.CancelFunc, sessionID string, cmd []string, rows, cols uint) {
	if len(cmd) == 0 {
		for _, sh := range []string{"/bin/bash", "/bin/sh"} {
			if _, err := os.Stat(sh); err == nil {
				cmd = []string{sh, "-l"} // login shell → starts in HOME
				break
			}
		}
	}

	home := os.Getenv("HOME")
	if home == "" {
		home = "/root"
	}
	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Dir = home
	c.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")

	ptmx, err := pty.Start(c)
	if err != nil {
		cancel()
		a.sendExecData(sessionID, nil, fmt.Sprintf("failed to open host terminal: %v", err))
		return
	}

	// Set initial window size
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})

	a.execSessions.Store(sessionID, &execSession{ptmx: ptmx, cancel: cancel})

	go func() {
		defer func() {
			ptmx.Close()
			_ = c.Process.Kill()
			a.execSessions.Delete(sessionID)
			a.sendExecEnd(sessionID)
		}()
		ch := make(chan []byte, 64)
		go func() {
			defer close(ch)
			buf := make([]byte, 4096)
			for {
				n, err := ptmx.Read(buf)
				if n > 0 {
					chunk := make([]byte, n)
					copy(chunk, buf[:n])
					ch <- chunk
				}
				if err != nil {
					return
				}
			}
		}()
		a.coalesceExecOutput(ctx, sessionID, ch)
	}()
}

// coalesceExecOutput drains raw output chunks from ch (fed by a dedicated
// blocking-read goroutine at each exec call site) and forwards them to the
// browser as batched EXEC_DATA messages, instead of one WS message per
// underlying read syscall. A command that prints a lot of output quickly
// (e.g. `ls -laR /`) can otherwise generate thousands of tiny WS messages
// within milliseconds — each one costs a JSON parse + base64 decode +
// xterm.js render call on the browser's single JS thread, which is what
// shows up as terminal lag/stutter (input appears "stuck" because the JS
// thread is busy processing a backlog, then catches up all at once). It
// also reduces pressure on the relay's per-connection outbound queue.
// Batching output for a few milliseconds is imperceptible to a human typing
// or reading, but decisive for message count — the same technique other
// browser-terminal relays (ttyd, gotty) use.
func (a *WSAgent) coalesceExecOutput(ctx context.Context, sessionID string, ch <-chan []byte) {
	const flushInterval = 8 * time.Millisecond
	const flushSize = 32 * 1024

	var pending []byte
	timer := time.NewTimer(flushInterval)
	if !timer.Stop() {
		<-timer.C
	}
	timerActive := false
	flush := func() {
		if len(pending) > 0 {
			a.sendExecData(sessionID, pending, "")
			pending = nil
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case chunk, ok := <-ch:
			if !ok {
				flush()
				return
			}
			pending = append(pending, chunk...)
			if len(pending) >= flushSize {
				flush()
				if timerActive {
					if !timer.Stop() {
						<-timer.C
					}
					timerActive = false
				}
			} else if !timerActive {
				timer.Reset(flushInterval)
				timerActive = true
			}
		case <-timer.C:
			timerActive = false
			flush()
		}
	}
}

// startDockerExec opens an exec session inside a container.
func (a *WSAgent) startDockerExec(ctx context.Context, cancel context.CancelFunc, sessionID, rawContainerID string, cmd []string, rows, cols uint) {
	if len(cmd) == 0 {
		cmd = []string{"/bin/sh"}
	}
	containerID := normalizeEntityID(rawContainerID)

	if a.actionExecutor == nil {
		cancel()
		a.sendExecData(sessionID, nil, "action executor not available")
		return
	}

	sess, err := a.actionExecutor.DockerExec(ctx, containerID, cmd, rows, cols)
	if err != nil {
		cancel()
		a.sendExecData(sessionID, nil, fmt.Sprintf("docker exec failed: %v", err))
		return
	}

	a.execSessions.Store(sessionID, &execSession{dockerSess: sess, cancel: cancel})

	go func() {
		defer func() {
			sess.Attach.Close()
			a.execSessions.Delete(sessionID)
			a.sendExecEnd(sessionID)
		}()
		ch := make(chan []byte, 64)
		go func() {
			defer close(ch)
			buf := make([]byte, 4096)
			for {
				n, err := sess.Attach.Reader.Read(buf)
				if n > 0 {
					chunk := make([]byte, n)
					copy(chunk, buf[:n])
					ch <- chunk
				}
				if err != nil {
					if err != io.EOF {
						log.Printf("[exec] docker read error session=%s: %v", sessionID, err)
					}
					return
				}
			}
		}()
		a.coalesceExecOutput(ctx, sessionID, ch)
	}()
}

// startLXDExec opens an exec session inside an LXD/Incus container.
func (a *WSAgent) startLXDExec(ctx context.Context, cancel context.CancelFunc, sessionID, rawContainerID string, cmd []string, rows, cols uint) {
	if len(cmd) == 0 {
		cmd = []string{"/bin/sh"}
	}
	containerID := normalizeEntityID(rawContainerID)

	if a.actionExecutor == nil {
		cancel()
		a.sendExecData(sessionID, nil, "action executor not available")
		return
	}

	sess, err := a.actionExecutor.LXDExec(ctx, containerID, cmd, rows, cols)
	if err != nil {
		cancel()
		a.sendExecData(sessionID, nil, fmt.Sprintf("lxd exec failed: %v", err))
		return
	}

	a.execSessions.Store(sessionID, &execSession{dockerSess: sess, lxd: true, cancel: cancel})

	go func() {
		defer func() {
			sess.Attach.Close()
			a.actionExecutor.LXDCloseExec(sess.ExecID)
			a.execSessions.Delete(sessionID)
			a.sendExecEnd(sessionID)
		}()
		ch := make(chan []byte, 64)
		go func() {
			defer close(ch)
			buf := make([]byte, 4096)
			for {
				n, err := sess.Attach.Reader.Read(buf)
				if n > 0 {
					chunk := make([]byte, n)
					copy(chunk, buf[:n])
					ch <- chunk
				}
				if err != nil {
					if err != io.EOF {
						log.Printf("[exec] lxd read error session=%s: %v", sessionID, err)
					}
					return
				}
			}
		}()
		a.coalesceExecOutput(ctx, sessionID, ch)
	}()
}

// startK8sExec opens an exec session inside a Kubernetes pod.
func (a *WSAgent) startK8sExec(ctx context.Context, cancel context.CancelFunc, sessionID, namespace, podName, containerName string, cmd []string) {
	if a.actionExecutor == nil {
		cancel()
		a.sendExecData(sessionID, nil, "action executor not available")
		return
	}

	// pipeWriter streams pod output back to the browser
	pr, pw := io.Pipe()

	sess, err := a.actionExecutor.KubernetesExec(ctx, namespace, normalizeEntityID(podName), containerName, cmd, pw)
	if err != nil {
		cancel()
		pw.Close()
		pr.Close()
		a.sendExecData(sessionID, nil, fmt.Sprintf("pod exec failed: %v", err))
		return
	}

	a.execSessions.Store(sessionID, &execSession{k8sSess: sess, cancel: cancel})

	go func() {
		defer func() {
			pw.Close()
			pr.Close()
			a.execSessions.Delete(sessionID)
			a.sendExecEnd(sessionID)
		}()
		ch := make(chan []byte, 64)
		go func() {
			defer close(ch)
			buf := make([]byte, 4096)
			for {
				n, err := pr.Read(buf)
				if n > 0 {
					chunk := make([]byte, n)
					copy(chunk, buf[:n])
					ch <- chunk
				}
				if err != nil {
					return
				}
			}
		}()
		a.coalesceExecOutput(ctx, sessionID, ch)
	}()
}

// loadExecSession looks up an active exec session, retrying briefly instead
// of failing immediately. EXEC_START is dispatched to its own goroutine to
// spawn the PTY/docker/k8s session (so a slow spawn can't stall the WS read
// loop), and EXEC_INPUT/RESIZE/END each arrive in their own goroutine too
// (see the dispatch switch above) — so a fast-following EXEC_INPUT can win
// the race and run before EXEC_START finishes registering the session,
// silently dropping input typed or pasted right as a terminal opens. The
// retry window is generous (PTY/exec spawn is normally sub-50ms) but bounded
// so a genuinely unknown/already-ended session doesn't hang the goroutine.
func (a *WSAgent) loadExecSession(sessionID string) (*execSession, bool) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if val, ok := a.execSessions.Load(sessionID); ok {
			return val.(*execSession), true
		}
		if time.Now().After(deadline) {
			return nil, false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// execInputQueues gives each terminal session a single writer goroutine so
// keystrokes reach the PTY in the order they were typed, without the read
// loop waiting on a slow write. All methods are called from Run's select
// loop only, so enqueue and close never race.
type execInputQueues struct {
	a      *WSAgent
	queues map[string]chan json.RawMessage
}

func newExecInputQueues(a *WSAgent) *execInputQueues {
	return &execInputQueues{a: a, queues: make(map[string]chan json.RawMessage)}
}

func execSessionID(data json.RawMessage) string {
	var req struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(data, &req)
	return req.SessionID
}

func (q *execInputQueues) enqueue(data json.RawMessage) {
	id := execSessionID(data)
	ch, ok := q.queues[id]
	if !ok {
		ch = make(chan json.RawMessage, 256)
		q.queues[id] = ch
		go func() {
			for d := range ch {
				q.a.handleExecInput(d)
			}
		}()
	}
	ch <- data
}

func (q *execInputQueues) close(data json.RawMessage) {
	id := execSessionID(data)
	if ch, ok := q.queues[id]; ok {
		close(ch)
		delete(q.queues, id)
	}
}

func (q *execInputQueues) closeAll() {
	for id, ch := range q.queues {
		close(ch)
		delete(q.queues, id)
	}
}

func (a *WSAgent) handleExecInput(data json.RawMessage) {
	var req struct {
		SessionID string `json:"session_id"`
		Data      string `json:"data"` // base64-encoded
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return
	}
	es, ok := a.loadExecSession(req.SessionID)
	if !ok {
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(req.Data)
	if err != nil {
		return
	}
	if es.ptmx != nil {
		_, _ = es.ptmx.Write(decoded)
	} else if es.dockerSess != nil {
		_, _ = es.dockerSess.Attach.Conn.Write(decoded)
	} else if es.k8sSess != nil {
		_, _ = es.k8sSess.Write(decoded)
	}
}

func (a *WSAgent) handleExecResize(data json.RawMessage) {
	var req struct {
		SessionID string `json:"session_id"`
		Rows      uint   `json:"rows"`
		Cols      uint   `json:"cols"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return
	}
	es, ok := a.loadExecSession(req.SessionID)
	if !ok {
		return
	}
	if es.ptmx != nil {
		_ = pty.Setsize(es.ptmx, &pty.Winsize{Rows: uint16(req.Rows), Cols: uint16(req.Cols)})
	} else if es.dockerSess != nil && a.actionExecutor != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if es.lxd {
			_ = a.actionExecutor.LXDExecResize(ctx, es.dockerSess.ExecID, req.Rows, req.Cols)
		} else {
			_ = a.actionExecutor.DockerExecResize(ctx, es.dockerSess.ExecID, req.Rows, req.Cols)
		}
	}
}

func (a *WSAgent) handleExecEnd(data json.RawMessage) {
	var req struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(data, &req); err != nil {
		return
	}
	es, ok := a.loadExecSession(req.SessionID)
	if !ok {
		return
	}
	es.cancel()
	if es.ptmx != nil {
		es.ptmx.Close()
	} else if es.dockerSess != nil {
		es.dockerSess.Attach.Close()
	} else if es.k8sSess != nil {
		es.k8sSess.Close()
	}
	a.execSessions.Delete(req.SessionID)
}

func (a *WSAgent) sendExecData(sessionID string, data []byte, errMsg string) {
	payload := map[string]interface{}{
		"session_id": sessionID,
		"data":       base64.StdEncoding.EncodeToString(data),
		"error":      errMsg,
	}
	raw, err := marshalEnvelope("EXEC_DATA", payload)
	if err != nil {
		return
	}
	_ = a.sendRaw(raw)
}

func (a *WSAgent) sendExecEnd(sessionID string) {
	payload := map[string]interface{}{"session_id": sessionID}
	raw, err := marshalEnvelope("EXEC_END", payload)
	if err != nil {
		return
	}
	_ = a.sendRaw(raw)
}

// mapFrontendActionType maps the frontend action type string to an ActionType constant.
// Returns the ActionType and an optional layer override (empty = keep original).
func mapFrontendActionType(frontendType string) (actions.ActionType, string) {
	switch frontendType {
	// Docker container
	case "docker_restart_container":
		return actions.ActionRestartContainer, "docker"
	case "docker_stop_container":
		return actions.ActionStopContainer, "docker"
	case "docker_start_container":
		return actions.ActionStartContainer, "docker"
	// LXD/Incus container
	case "lxd_restart_container":
		return actions.ActionRestartContainer, "lxd"
	case "lxd_stop_container":
		return actions.ActionStopContainer, "lxd"
	case "lxd_start_container":
		return actions.ActionStartContainer, "lxd"
	case "docker_update_container_image":
		return actions.ActionDockerUpdateImage, "docker"
	case "docker_pull_image":
		return actions.ActionDockerPullImage, "docker"
	case "docker_remove_image":
		return actions.ActionDockerRemoveImage, "docker"
	// K8s workloads
	case "k8s_restart_deployment", "k8s_restart_statefulset", "k8s_restart_daemonset", "k8s_rollout_restart":
		return actions.ActionK8sRolloutRestart, "kubernetes"
	case "k8s_rollout_undo":
		return actions.ActionK8sRolloutUndo, "kubernetes"
	case "k8s_update_image":
		return actions.ActionK8sUpdateImage, "kubernetes"
	case "k8s_scale_deployment":
		return actions.ActionK8sScaleDeployment, "kubernetes"
	case "k8s_scale_statefulset":
		return actions.ActionK8sScaleStatefulSet, "kubernetes"
	case "k8s_get_logs":
		return actions.ActionK8sGetLogs, "kubernetes"
	// K8s delete
	case "k8s_delete_pod":
		return actions.ActionK8sDeletePod, "kubernetes"
	case "k8s_delete_job":
		return actions.ActionK8sDeleteJob, "kubernetes"
	case "k8s_delete_deployment":
		return actions.ActionK8sDeleteDeployment, "kubernetes"
	case "k8s_delete_service":
		return actions.ActionK8sDeleteService, "kubernetes"
	// K8s node
	case "k8s_cordon_node":
		return actions.ActionK8sCordonNode, "kubernetes"
	case "k8s_uncordon_node":
		return actions.ActionK8sUnCordonNode, "kubernetes"
	case "k8s_drain_node":
		return actions.ActionK8sDrainNode, "kubernetes"
	// K8s configmap / secret
	case "k8s_get_configmap":
		return actions.ActionK8sGetConfigMap, "kubernetes"
	case "k8s_update_configmap":
		return actions.ActionK8sUpdateConfigMap, "kubernetes"
	case "k8s_get_secret":
		return actions.ActionK8sGetSecret, "kubernetes"
	case "k8s_update_secret":
		return actions.ActionK8sUpdateSecret, "kubernetes"
	// K8s apply / generic delete
	case "k8s_apply_manifest":
		return actions.ActionK8sApplyManifest, "kubernetes"
	case "k8s_delete_resource":
		return actions.ActionK8sDeleteResource, "kubernetes"
	// K8s port-forward
	case "k8s_port_forward":
		return actions.ActionK8sPortForward, "kubernetes"
	case "k8s_stop_port_forward":
		return actions.ActionK8sStopPortForward, "kubernetes"
	// Host
	case "update_agent":
		return actions.ActionUpdateAgent, "host"
	case "restart_service", "service_restart":
		return actions.ActionRestartService, "host"
	case "service_stop":
		return actions.ActionStopService, "host"
	case "service_start":
		return actions.ActionStartService, "host"
	case "process_kill":
		return actions.ActionKillProcess, "host"
	default:
		return actions.ActionType(frontendType), ""
	}
}

// normalizeEntityID strips type prefixes like "container/", "container:", "pod/", "deployment/" from entity IDs.
// normalizeEntityID strips a graph-node ID down to the bare resource name a
// backend API expects. Node IDs are "type/name" for most resources
// (e.g. "container/abc123") but "pod/<namespace>/<name>" for pods — three
// segments, not two. Stripping only up to the FIRST separator (as this used
// to) leaves "<namespace>/<name>" for pods, which every k8s API call this
// feeds (GetLogs, exec, port-forward) rejects outright since resource names
// can't contain "/". Stripping through the LAST separator instead correctly
// yields the bare name for both 2- and 3-segment ID formats.
func normalizeEntityID(id string) string {
	if i := strings.LastIndex(id, "/"); i >= 0 {
		return id[i+1:]
	}
	if i := strings.LastIndex(id, ":"); i >= 0 {
		return id[i+1:]
	}
	return id
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	return n
}

// sendActionResult sends an action result back to the browser
func (a *WSAgent) sendActionResult(actionID string, success bool, message, errorMsg string, details map[string]interface{}) {
	result := map[string]interface{}{
		"action_id": actionID,
		"success":   success,
		"message":   message,
		"error":     errorMsg,
		"details":   details,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}

	raw, err := marshalEnvelope("ACTION_RESULT", result)
	if err != nil {
		log.Printf("Failed to marshal action result: %v", err)
		return
	}

	if err := a.sendRaw(raw); err != nil {
		log.Printf("Failed to send action result: %v", err)
	}
}

// sendActionProgress sends action progress updates to the browser
func (a *WSAgent) sendActionProgress(actionID, status string, progress int, message string) {
	progressData := map[string]interface{}{
		"action_id": actionID,
		"status":    status,
		"progress":  progress,
		"message":   message,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}

	raw, err := marshalEnvelope("ACTION_PROGRESS", progressData)
	if err != nil {
		log.Printf("Failed to marshal action progress: %v", err)
		return
	}

	if err := a.sendRaw(raw); err != nil {
		log.Printf("Failed to send action progress: %v", err)
	}
}
