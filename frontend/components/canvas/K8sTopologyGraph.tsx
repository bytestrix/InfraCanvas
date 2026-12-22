'use client'

import {
  createContext,
  memo,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type RefObject,
} from 'react'
import ReactFlow, {
  Background,
  BackgroundVariant,
  Handle,
  Position,
  ReactFlowProvider,
  useReactFlow,
  useStoreApi,
  type Edge,
  type EdgeProps,
  type EdgeTypes,
  type Node,
  type NodeProps,
  type NodeTypes,
  type ReactFlowInstance,
} from 'reactflow'
import 'reactflow/dist/style.css'
import { Maximize, Minus, Plus } from 'lucide-react'

import NodeSvgIcon from './NodeSvgIcon'
import { HEALTH_COLORS, type GraphNode, type NodeHealth } from '@/types'
import { typeLabel } from '@/lib/filters'
import {
  computeK8sTopology,
  type K8sTopoEdgeData,
  type K8sTopoNodeData,
  type K8sTopologyLayout,
  type TopoKind,
} from '@/lib/k8sTopology'

// ─── Interaction store (per topology instance) ──────────────────────────────

interface TopoActiveRef {
  id: string
  kind: TopoKind
  parentId: string | null
  groupId: string | null
}

interface TopoState {
  hovered: TopoActiveRef | null
  selected: TopoActiveRef | null
  searchActive: boolean
  searchMatchIds: Set<string>
  searchContextIds: Set<string>
  pointer: { x: number; y: number }
}

const EMPTY_ID_SET = new Set<string>()

function createTopoStore() {
  let state: TopoState = {
    hovered: null,
    selected: null,
    searchActive: false,
    searchMatchIds: EMPTY_ID_SET,
    searchContextIds: EMPTY_ID_SET,
    pointer: { x: 0, y: 0 },
  }
  const listeners = new Set<() => void>()
  const emit = () => {
    for (const l of listeners) l()
  }
  const set = (patch: Partial<TopoState>) => {
    const next = { ...state, ...patch }
    if (
      next.hovered === state.hovered &&
      next.selected === state.selected &&
      next.pointer === state.pointer
    ) {
      return
    }
    state = next
    emit()
  }
  return {
    getState: () => state,
    subscribe: (l: () => void) => {
      listeners.add(l)
      return () => {
        listeners.delete(l)
      }
    },
    setHovered(ref: TopoActiveRef | null) {
      if (state.hovered?.id === ref?.id) return
      set({ hovered: ref })
    },
    clearHover() {
      if (state.hovered === null) return
      set({ hovered: null })
    },
    setSelected(ref: TopoActiveRef | null) {
      if (state.selected?.id === ref?.id) return
      set({ selected: ref })
    },
    setPointer(x: number, y: number) {
      if (state.pointer.x === x && state.pointer.y === y) return
      set({ pointer: { x, y } })
    },
    setSearch(matchIds: Set<string>, contextIds: Set<string>, active: boolean) {
      if (
        state.searchActive === active &&
        state.searchMatchIds === matchIds &&
        state.searchContextIds === contextIds
      ) {
        return
      }
      state = { ...state, searchActive: active, searchMatchIds: matchIds, searchContextIds: contextIds }
      emit()
    },
  }
}

type TopoStore = ReturnType<typeof createTopoStore>
const TopoStoreContext = createContext<TopoStore | null>(null)

function useTopoStore<T>(selector: (s: TopoState) => T): T {
  const store = useContext(TopoStoreContext)!
  return useSyncExternalStore(
    store.subscribe,
    () => selector(store.getState()),
    () => selector(store.getState()),
  )
}

interface TopoHandlers {
  onSelectType?: (typeKey: string) => void
  onSelectGroup?: (groupKey: string) => void
  onSelectResource?: (resourceId: string) => void
  onSelectAll?: () => void
}

function activeRefFor(id: string, d: K8sTopoNodeData): TopoActiveRef {
  return { id, kind: d.kind, parentId: d.parentId, groupId: d.groupId }
}

// Local fallback matcher for callers that do not pass precomputed search ids.
function nodeMatchesSearch(node: GraphNode, query: string): boolean {
  const terms = query.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (terms.length === 0) return false
  const m = (node.metadata ?? {}) as Record<string, unknown>
  const parts: string[] = [node.label ?? '', node.id ?? '', node.type ?? '', typeLabel(node.type)]
  const push = (v: unknown) => {
    if (typeof v === 'string' && v) parts.push(v)
    else if (typeof v === 'number') parts.push(String(v))
  }
  for (const key of [
    'name', 'app', 'image', 'clusterIP', 'ip', 'ip_address', 'hostname',
    'node', 'nodeName', 'host', 'message', 'objectName', 'objectKind',
    'serviceType', 'storageClass', 'category', 'namespace',
  ]) {
    push(m[key])
  }
  if (m.labels && typeof m.labels === 'object') {
    for (const [k, v] of Object.entries(m.labels as Record<string, unknown>)) {
      push(k)
      push(v)
    }
  }
  if (m.annotations && typeof m.annotations === 'object') {
    let n = 0
    for (const [k, v] of Object.entries(m.annotations as Record<string, unknown>)) {
      push(k)
      if (n < 40) push(v)
      n += 1
    }
  }
  const hay = parts.join(' ').toLowerCase()
  return terms.every((t) => hay.includes(t))
}

// ─── Node visuals ────────────────────────────────────────────────────────────

const CENTER_HANDLE_STYLE: React.CSSProperties = {
  left: '50%',
  top: '50%',
  right: 'auto',
  bottom: 'auto',
  transform: 'translate(-50%, -50%)',
  width: 2,
  height: 2,
  minWidth: 0,
  minHeight: 0,
  padding: 0,
  border: 'none',
  background: 'transparent',
  opacity: 0,
  pointerEvents: 'none',
}

function CenterHandles() {
  return (
    <>
      <Handle type="target" position={Position.Top} style={CENTER_HANDLE_STYLE} isConnectable={false} />
      <Handle type="source" position={Position.Top} style={CENTER_HANDLE_STYLE} isConnectable={false} />
    </>
  )
}

function labelOrigin(side: K8sTopoNodeData['labelSide']): React.CSSProperties {
  switch (side) {
    case 'left':
      return { transformOrigin: 'right center' }
    case 'top':
      return { transformOrigin: 'center bottom' }
    case 'bottom':
      return { transformOrigin: 'center top' }
    default:
      return { transformOrigin: 'left center' }
  }
}

function labelAnchor(side: K8sTopoNodeData['labelSide'], gap: number): React.CSSProperties {
  switch (side) {
    case 'left':
      return { right: `calc(100% + ${gap}px)`, top: '50%', transform: 'translateY(-50%)' }
    case 'top':
      return { left: '50%', bottom: `calc(100% + ${gap}px)`, transform: 'translateX(-50%)' }
    case 'bottom':
      return { left: '50%', top: `calc(100% + ${gap}px)`, transform: 'translateX(-50%)' }
    default:
      return { left: `calc(100% + ${gap}px)`, top: '50%', transform: 'translateY(-50%)' }
  }
}

function TopoLabel({
  data,
  isLeaf,
}: {
  data: K8sTopoNodeData
  isLeaf: boolean
}) {
  const hub = !isLeaf
  const gap = hub ? 8 : 6
  const side = data.labelSide
  const health = (data.health ?? 'unknown') as NodeHealth
  const healthColor = HEALTH_COLORS[health] ?? '#64748b'
  return (
    <div
      style={{
        position: 'absolute',
        ...labelAnchor(side, gap),
        pointerEvents: 'none',
        zIndex: 7,
      }}
    >
      <div
        className={`k8s-topo-label${isLeaf ? ' is-leaf' : ' is-hub'}`}
        style={{
          scale: 'var(--k8s-inv, 1)',
          ...labelOrigin(side),
        }}
      >
        <span className="k8s-topo-label-head">
          <span className="k8s-topo-label-title">{data.label}</span>
          {hub && typeof data.count === 'number' && (
            <span
              className="k8s-topo-label-count"
              style={{
                borderColor: health === 'healthy' ? `${data.color}80` : `${healthColor}88`,
              }}
            >
              <span
                aria-hidden
                className="k8s-topo-label-dot"
                style={{ background: healthColor }}
              />
              {data.count}
            </span>
          )}
        </span>
        {hub && data.subtitle && <span className="k8s-topo-label-sub">{data.subtitle}</span>}
      </div>
    </div>
  )
}

function TopoNodeImpl({ id, data }: NodeProps<K8sTopoNodeData>) {
  const key = useTopoStore((s) => {
    const a = s.hovered ?? s.selected
    let rel = 'none'
    if (a) {
      if (a.id === id) rel = 'self'
      else if (data.parentId === a.id) rel = 'child'
      else if (a.parentId === id) rel = 'parent'
      else if (a.kind === 'group' && data.groupId === a.id) rel = 'group'
      else if (data.kind === 'group' && a.groupId === id) rel = 'group'
      else rel = 'dim'
    }
    const searchMatch = s.searchActive && s.searchMatchIds.has(id)
    const searchRelated = s.searchActive && s.searchContextIds.has(id)
    return `${rel}|${s.hovered?.id === id ? '1' : '0'}|${s.selected?.id === id ? '1' : '0'}|${s.searchActive ? '1' : '0'}|${searchMatch ? '1' : '0'}|${searchRelated ? '1' : '0'}`
  })
  const [rel, hv, sv, sa, sm, sr] = key.split('|')
  const hovered = hv === '1'
  const selected = sv === '1'
  const searchActive = sa === '1'
  const searchMatch = sm === '1'
  const searchRelated = sr === '1'
  const searchContextHub = searchRelated && !searchMatch && data.kind !== 'resource'
  const searchDim = searchActive && !searchRelated
  const store = useContext(TopoStoreContext)!

  const { radius, kind, color, iconType } = data
  const isLeaf = kind === 'resource'
  const isRoot = kind === 'root'
  const isGroup = kind === 'group'
  const isType = kind === 'type'
  const size = radius * 2
  const accent = color
  const health = (data.health ?? 'unknown') as NodeHealth
  const healthColor = HEALTH_COLORS[health] ?? '#64748b'
  const ref = activeRefFor(id, data)

  const dim = rel === 'dim' || searchDim
  const active = rel === 'self'
  const related = rel === 'child' || rel === 'parent' || rel === 'group'
  const scale = hovered
    ? isLeaf ? 1.55 : isRoot ? 1.06 : 1.12
    : selected
      ? isLeaf ? 1.35 : 1.06
      : searchMatch
        ? isLeaf ? 1.45 : 1.1
        : related
          ? 1.03
          : 1

  return (
    <div
      className={`k8s-topo-node k8s-topo-${kind}${isLeaf ? ' is-leaf' : ''}${active ? ' is-active' : ''}${related ? ' is-related' : ''}${searchMatch ? ' is-search' : ''}${searchContextHub ? ' is-search-context' : ''}${searchDim ? ' is-search-dim' : ''}`}
      style={{
        position: 'relative',
        width: size,
        height: size,
        opacity: searchDim ? 0.18 : dim ? 0.26 : 1,
        transform: `scale(${scale})`,
        transformOrigin: 'center center',
        transition: 'opacity 160ms ease, transform 150ms ease',
        cursor: 'pointer',
        userSelect: 'none',
        zIndex: searchMatch ? 30 : searchContextHub ? 18 : hovered || selected ? 24 : related ? 16 : isRoot ? 6 : isGroup ? 5 : isType ? 4 : 1,
      }}
      onMouseEnter={() => store.setHovered(ref)}
      onMouseLeave={() => store.clearHover()}
    >
      <CenterHandles />

      {/* Halo */}
      <span
        aria-hidden
        style={{
          position: 'absolute',
          inset: isLeaf ? -5 : isRoot ? -11 : isGroup ? -8 : -6,
          borderRadius: '50%',
          border: `2px ${searchMatch && !active && !hovered ? 'dashed' : 'solid'} ${
            active
              ? 'var(--k8s-selected)'
              : searchMatch || searchContextHub
                ? '#38bdf8'
                : hovered
                  ? accent
                  : related
                    ? `${accent}cc`
                    : 'transparent'
          }`,
          opacity: active || hovered || related || searchMatch ? 1 : searchContextHub ? 0.6 : 0,
          boxShadow: active
            ? '0 0 18px rgba(168,85,247,0.65)'
            : searchMatch
              ? '0 0 20px rgba(56,189,248,0.8)'
              : searchContextHub
                ? '0 0 12px rgba(56,189,248,0.42)'
                : hovered || related
                  ? `0 0 14px ${accent}77`
                  : 'none',
          pointerEvents: 'none',
          transition: 'opacity 150ms ease, box-shadow 150ms ease',
          zIndex: 2,
        }}
      />

      {/* Non-healthy ring */}
      {!isLeaf && (health === 'degraded' || health === 'unhealthy') && (
        <span
          aria-hidden
          style={{
            position: 'absolute',
            inset: isRoot ? -5 : -3,
            borderRadius: '50%',
            border: `1.5px solid ${healthColor}`,
            opacity: 0.85,
            boxShadow: `0 0 10px ${healthColor}55`,
            pointerEvents: 'none',
            zIndex: 1,
          }}
        />
      )}

      {isLeaf ? (
        <div
          style={{
            position: 'absolute',
            inset: 0,
            borderRadius: '50%',
            background: `radial-gradient(circle at 35% 30%, ${accent}, ${accent}aa 55%, var(--k8s-node-core) 100%)`,
            border: `1.5px solid ${searchMatch ? '#7dd3fc' : health === 'healthy' ? `${accent}dd` : healthColor}`,
            boxShadow: searchMatch
              ? '0 0 14px rgba(56,189,248,0.85)'
              : active || hovered
                ? `0 0 12px ${accent}aa`
                : 'var(--k8s-node-shadow)',
            transition: 'box-shadow 150ms ease, border-color 150ms ease',
            zIndex: 3,
          }}
        />
      ) : (
        <>
          <span
            aria-hidden
            style={{
              position: 'absolute',
              inset: isRoot ? -5 : -4,
              borderRadius: '50%',
              border: `1.25px solid ${accent}70`,
              boxShadow: `0 0 12px ${accent}55`,
              pointerEvents: 'none',
              zIndex: 2,
            }}
          />
          <span
            aria-hidden
            style={{
              position: 'absolute',
              inset: isRoot ? -13 : isGroup ? -11 : -9,
              borderRadius: '50%',
              border: `1px dashed ${accent}45`,
              pointerEvents: 'none',
              zIndex: 1,
            }}
          />
          <div
            style={{
              position: 'absolute',
              inset: 0,
              borderRadius: '50%',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              background: `radial-gradient(circle at 35% 28%, ${accent}48, var(--k8s-hub-core) 68%)`,
              border: `${isRoot ? 2.4 : 2}px solid ${active ? 'var(--k8s-selected-border)' : accent}`,
              boxShadow: `0 0 0 3px ${accent}2a, 0 0 ${hovered || active ? 28 : 18}px ${accent}77, inset 0 2px 4px var(--k8s-hub-inset)`,
              transition: 'border-color 150ms ease, box-shadow 150ms ease',
              zIndex: 3,
            }}
          >
            <span
              aria-hidden
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
                filter: `drop-shadow(0 0 6px ${accent}66)`,
              }}
            >
              <NodeSvgIcon type={isRoot ? 'cluster' : iconType} size={isRoot ? radius * 1.12 : radius * 1.05} />
            </span>
          </div>
        </>
      )}

      <TopoLabel data={data} isLeaf={isLeaf} />
    </div>
  )
}

const TopoNode = memo(TopoNodeImpl)

// ─── Edge visuals ────────────────────────────────────────────────────────────

const TopoEdgeImpl = memo(function TopoEdgeImpl({
  sourceX,
  sourceY,
  targetX,
  targetY,
  data,
}: EdgeProps<K8sTopoEdgeData>) {
  const mode = useTopoStore((s) => {
    if (!data) return 'hidden'
    if (s.searchActive) {
      if (data.kind === 'leaf') {
        return s.searchMatchIds.has(data.targetId) ? 'search-active' : 'search-dim'
      }
      const sourceInPath = s.searchContextIds.has(data.sourceId)
      const targetInPath = s.searchContextIds.has(data.targetId)
      return sourceInPath && targetInPath ? 'search-active' : 'search-dim'
    }
    const a = s.hovered ?? s.selected
    if (!a) return 'normal'
    if (a.id === data.sourceId || a.id === data.targetId) return 'active'
    if (a.kind === 'group' && data.kind === 'leaf' && data.groupId === a.id) return 'active'
    return 'dim'
  })

  if (!data || mode === 'hidden') return null
  const dx = targetX - sourceX
  const dy = targetY - sourceY
  const dist = Math.hypot(dx, dy)
  if (dist < 2) return null
  const ux = dx / dist
  const uy = dy / dist
  const startX = sourceX + ux * (data.sourceRadius + 3)
  const startY = sourceY + uy * (data.sourceRadius + 3)
  const endX = targetX - ux * (data.targetRadius + 3)
  const endY = targetY - uy * (data.targetRadius + 3)
  if ((endX - startX) * ux + (endY - startY) * uy <= 0) return null

  const baseOpacity = data.kind === 'root' ? 0.55 : data.kind === 'group' ? 0.42 : 0.15
  const highlighted = mode === 'active' || mode === 'search-active'
  const opacity =
    mode === 'normal'
      ? baseOpacity
      : mode === 'active'
        ? 0.92
        : mode === 'search-active'
          ? 0.95
          : mode === 'search-dim'
            ? 0.04
            : 0.05
  const width = highlighted ? 1.8 : data.kind === 'leaf' ? 0.9 : 1.2
  const stroke = mode === 'search-active' ? '#38bdf8' : data.color
  const d = `M ${startX.toFixed(2)} ${startY.toFixed(2)} L ${endX.toFixed(2)} ${endY.toFixed(2)}`

  return (
    <g style={{ pointerEvents: 'none' }} aria-hidden>
      {highlighted && (
        <path
          d={d}
          fill="none"
          stroke={stroke}
          strokeWidth={5}
          strokeLinecap="round"
          opacity={mode === 'search-active' ? 0.3 : 0.22}
          vectorEffect="non-scaling-stroke"
        />
      )}
      <path
        d={d}
        fill="none"
        stroke={stroke}
        strokeWidth={width}
        strokeLinecap="round"
        opacity={opacity}
        vectorEffect="non-scaling-stroke"
        style={{ transition: 'opacity 140ms ease' }}
      />
    </g>
  )
})

// ─── Viewport sync / controls ────────────────────────────────────────────────

function ZoomSync({ containerRef }: { containerRef: RefObject<HTMLDivElement | null> }) {
  const store = useStoreApi()
  useEffect(() => {
    const el = containerRef.current
    if (!el) return
    let lastZoom = -1
    let lastInv = ''
    let lastZoomAttr = ''
    const apply = (zoom: number) => {
      if (zoom === lastZoom) return
      lastZoom = zoom
      const rawInv = Math.min(2.6, Math.max(0.5, 1 / zoom))
      const inv = (Math.ceil(rawInv * 20) / 20).toFixed(2)
      if (inv !== lastInv) {
        lastInv = inv
        el.style.setProperty('--k8s-inv', inv)
      }
      const z = zoom >= 0.95 ? 'near' : zoom >= 0.62 ? 'mid' : 'far'
      if (z !== lastZoomAttr) {
        lastZoomAttr = z
        el.dataset.zoom = z
      }
    }
    apply(store.getState().transform[2])
    return store.subscribe((s) => apply(s.transform[2]))
  }, [store, containerRef])
  return null
}

function TopoControls() {
  const { fitView, zoomIn, zoomOut } = useReactFlow()
  const btn: React.CSSProperties = {
    height: 28,
    minWidth: 28,
    padding: '0 7px',
    display: 'inline-flex',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    border: 'none',
    borderRadius: 8,
    background: 'transparent',
    color: 'var(--k8s-text-soft)',
    fontSize: 11,
    cursor: 'pointer',
  }
  return (
    <div
      style={{
        position: 'absolute',
        left: 16,
        bottom: 16,
        zIndex: 12,
        display: 'flex',
        alignItems: 'center',
        gap: 2,
        padding: 4,
        borderRadius: 12,
        background: 'var(--k8s-panel-bg)',
        border: '1px solid var(--k8s-panel-border)',
        boxShadow: 'var(--k8s-panel-shadow)',
        backdropFilter: 'blur(10px)',
      }}
    >
      <button
        type="button"
        onClick={() => fitView({ padding: 0.04, duration: 350 })}
        title="Fit topology to view"
        aria-label="Fit topology to view"
        style={btn}
      >
        <Maximize size={13} strokeWidth={1.7} />
      </button>
      <span style={{ width: 1, height: 16, background: 'var(--k8s-sep)', margin: '0 2px' }} />
      <button
        type="button"
        onClick={() => zoomOut({ duration: 180 })}
        title="Zoom out"
        aria-label="Zoom out"
        style={btn}
      >
        <Minus size={13} strokeWidth={1.7} />
      </button>
      <button
        type="button"
        onClick={() => zoomIn({ duration: 180 })}
        title="Zoom in"
        aria-label="Zoom in"
        style={btn}
      >
        <Plus size={13} strokeWidth={1.7} />
      </button>
    </div>
  )
}

function TopoTooltip({
  nodeDataById,
  containerRef,
}: {
  nodeDataById: Map<string, K8sTopoNodeData>
  containerRef: RefObject<HTMLDivElement | null>
}) {
  const hoveredId = useTopoStore((s) => s.hovered?.id ?? '')
  const px = useTopoStore((s) => s.pointer.x)
  const py = useTopoStore((s) => s.pointer.y)
  const data = hoveredId ? nodeDataById.get(hoveredId) : undefined
  if (!data) return null
  const cw = containerRef.current?.clientWidth ?? 1000
  const ch = containerRef.current?.clientHeight ?? 600
  const W = 252
  const H = data.kind === 'resource' ? 74 : 92
  const left = px + 18 + W > cw ? Math.max(8, px - W - 14) : px + 18
  const top = py + 20 + H > ch ? Math.max(8, py - H - 12) : py + 20
  const health = (data.health ?? 'unknown') as NodeHealth
  const hc = HEALTH_COLORS[health] ?? '#64748b'
  let meta = ''
  if (data.kind === 'resource') {
    meta = [data.resourceType ? typeLabel(data.resourceType) : '', data.namespace ? `ns: ${data.namespace}` : '']
      .filter(Boolean)
      .join(' · ')
  } else if (data.kind === 'group') {
    meta = data.subtitle ?? ''
  } else if (data.kind === 'root') {
    meta = data.subtitle ?? ''
  } else if (data.kind === 'type') {
    meta = data.subtitle ?? ''
  }
  return (
    <div
      style={{
        position: 'absolute',
        left,
        top,
        width: W,
        zIndex: 45,
        padding: '9px 11px',
        borderRadius: 11,
        background: 'var(--k8s-tooltip-bg)',
        border: '1px solid var(--k8s-tooltip-border)',
        boxShadow: 'var(--k8s-tooltip-shadow)',
        color: 'var(--k8s-text-mid)',
        fontSize: 11,
        pointerEvents: 'none',
      }}
    >
      <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 3 }}>
        <span style={{ width: 6, height: 6, borderRadius: '50%', background: hc, flexShrink: 0 }} />
        <span
          style={{
            fontSize: 12,
            fontWeight: 600,
            color: 'var(--k8s-text-strong)',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          }}
        >
          {data.label}
        </span>
        {typeof data.count === 'number' && data.kind !== 'resource' && (
          <span
            style={{
              marginLeft: 'auto',
              fontFamily: 'var(--font-geist-mono, "Geist Mono", ui-monospace, monospace)',
              fontSize: 10,
              color: 'var(--k8s-text-soft)',
              flexShrink: 0,
            }}
          >
            {data.count} total
          </span>
        )}
      </div>
      {meta && <div style={{ color: 'var(--k8s-text-soft)', lineHeight: 1.35 }}>{meta}</div>}
      <div style={{ marginTop: 5, color: 'var(--k8s-text-muted)', fontSize: 10 }}>
        {data.kind === 'resource'
          ? `${health} · Click to inspect`
          : data.kind === 'root'
            ? 'Click to list all resources'
            : 'Click to open the resource list'}
      </div>
    </div>
  )
}

// ─── Public component ────────────────────────────────────────────────────────

export interface K8sTopologyGraphProps {
  graph: { nodes: GraphNode[] }
  /** Cluster display name shown as the root hub subtitle. */
  clusterName?: string | null
  /** Live Canvas search query. Matching resources are highlighted in place. */
  searchQuery?: string
  /** Precomputed resource ids matching the current search (optional). */
  searchMatchIds?: Set<string>
  onSelectType?: (typeKey: string) => void
  onSelectGroup?: (groupKey: string) => void
  onSelectResource?: (resourceId: string) => void
  onSelectAll?: () => void
  className?: string
}

const NODE_TYPES: NodeTypes = { k8sTopo: TopoNode }
const EDGE_TYPES: EdgeTypes = { k8sTopoEdge: TopoEdgeImpl }
const PRO_OPTIONS = { hideAttribution: true }
const MIN_ZOOM = 0.2
const MAX_ZOOM = 2.4

function K8sTopologyInner({
  graph,
  clusterName,
  searchQuery,
  searchMatchIds,
  onSelectType,
  onSelectGroup,
  onSelectResource,
  onSelectAll,
  className,
}: K8sTopologyGraphProps) {
  const layout: K8sTopologyLayout = useMemo(() => computeK8sTopology(graph.nodes, clusterName), [graph.nodes, clusterName])
  const store = useMemo(() => createTopoStore(), [])
  const searchText = searchQuery?.trim() ?? ''
  const searchRequested = searchText.length > 0
  const resolvedSearchMatchIds = useMemo(() => {
    if (!searchRequested) return EMPTY_ID_SET
    if (searchMatchIds) return searchMatchIds
    const ids = new Set<string>()
    for (const n of graph.nodes) {
      if (nodeMatchesSearch(n, searchText)) ids.add(n.id)
    }
    return ids
  }, [searchRequested, searchText, searchMatchIds, graph.nodes])
  const searchContextIds = useMemo(() => {
    const ids = new Set<string>()
    if (!searchRequested || resolvedSearchMatchIds.size === 0) return ids
    const dataById = new Map<string, K8sTopoNodeData>()
    for (const n of layout.nodes) dataById.set(n.id, n.data)
    for (const matchId of resolvedSearchMatchIds) {
      if (!dataById.has(matchId)) continue
      ids.add(matchId)
      let cur = dataById.get(matchId)
      let guard = 0
      while (cur && cur.parentId && guard < 16) {
        ids.add(cur.parentId)
        if (cur.groupId) ids.add(cur.groupId)
        cur = dataById.get(cur.parentId)
        guard += 1
      }
      if (cur?.groupId) ids.add(cur.groupId)
    }
    return ids
  }, [searchRequested, resolvedSearchMatchIds, layout])
  const searchActive = searchRequested && resolvedSearchMatchIds.size > 0
  useEffect(() => {
    store.setSearch(
      searchActive ? resolvedSearchMatchIds : EMPTY_ID_SET,
      searchActive ? searchContextIds : EMPTY_ID_SET,
      searchActive,
    )
  }, [store, searchActive, resolvedSearchMatchIds, searchContextIds])
  const handlersRef = useRef<TopoHandlers>({})
  handlersRef.current = { onSelectType, onSelectGroup, onSelectResource, onSelectAll }
  const nodeDataById = useMemo(() => {
    const m = new Map<string, K8sTopoNodeData>()
    for (const n of layout.nodes) m.set(n.id, n.data)
    return m
  }, [layout])

  const containerRef = useRef<HTMLDivElement | null>(null)
  const rfRef = useRef<ReactFlowInstance | null>(null)
  const [ready, setReady] = useState(false)
  const handleInit = useCallback((inst: ReactFlowInstance) => {
    rfRef.current = inst
    setReady(true)
  }, [])

  const fitKey = `${layout.nodes.length}:${layout.edges.length}:${layout.stats.resourceCount}`
  useEffect(() => {
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | null = null
    let attempts = 0
    const tryFit = () => {
      if (cancelled) return
      const rf = rfRef.current
      const ok = rf?.fitView({ padding: 0.04, duration: 0, maxZoom: 1 })
      attempts += 1
      if (!ok && attempts < 40) timer = setTimeout(tryFit, 70 + attempts * 10)
    }
    if (ready) timer = setTimeout(tryFit, 80)
    return () => {
      cancelled = true
      if (timer) clearTimeout(timer)
    }
  }, [fitKey, ready])

  const handleNodeClick = useCallback(
    (_: React.MouseEvent, node: Node<K8sTopoNodeData>) => {
      const d = node.data
      store.setSelected(activeRefFor(node.id, d))
      const h = handlersRef.current
      if (d.kind === 'root') h.onSelectAll?.()
      else if (d.kind === 'group' && d.groupKey) h.onSelectGroup?.(d.groupKey)
      else if (d.kind === 'type' && d.typeKey) h.onSelectType?.(d.typeKey)
      else if (d.kind === 'resource' && d.resourceId) h.onSelectResource?.(d.resourceId)
    },
    [store],
  )

  const handlePaneClick = useCallback(() => {
    store.setSelected(null)
  }, [store])

  const handleMouseMove = useCallback(
    (e: React.MouseEvent) => {
      const rect = containerRef.current?.getBoundingClientRect()
      if (!rect) return
      store.setPointer(e.clientX - rect.left, e.clientY - rect.top)
    },
    [store],
  )

  const handleMouseLeave = useCallback(() => {
    store.clearHover()
  }, [store])

  const edgesToRender = layout.edges as Edge[]

  return (
    <TopoStoreContext.Provider value={store}>
      <div
        ref={containerRef}
        className={`k8s-topo${className ? ` ${className}` : ''}`}
        data-zoom="far"
        onMouseMove={handleMouseMove}
        onMouseLeave={handleMouseLeave}
      >
        <ZoomSync containerRef={containerRef} />
        {searchRequested && (
          <div
            role="status"
            aria-live="polite"
            style={{
              position: 'absolute',
              top: 12,
              right: 14,
              zIndex: 12,
              padding: '5px 10px',
              borderRadius: 999,
              background: 'var(--k8s-panel-bg)',
              border: `1px solid ${resolvedSearchMatchIds.size === 0 ? 'rgba(245,158,11,0.45)' : 'rgba(56,189,248,0.5)'}`,
              boxShadow: 'var(--k8s-panel-shadow)',
              color: 'var(--k8s-text-mid)',
              fontSize: 11,
              pointerEvents: 'none',
              maxWidth: 320,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            }}
          >
            <span style={{ color: resolvedSearchMatchIds.size === 0 ? '#fbbf24' : '#7dd3fc', fontWeight: 600 }}>
              {resolvedSearchMatchIds.size === 0 ? 'No matches' : `${resolvedSearchMatchIds.size} match${resolvedSearchMatchIds.size === 1 ? '' : 'es'}`}
            </span>
            <span style={{ color: 'var(--k8s-text-soft)' }}> · “{searchText.length > 24 ? `${searchText.slice(0, 24)}…` : searchText}”</span>
          </div>
        )}
        <ReactFlow
          className="k8s-topo-flow"
          nodes={layout.nodes}
          edges={edgesToRender}
          nodeTypes={NODE_TYPES}
          edgeTypes={EDGE_TYPES}
          onInit={handleInit}
          onNodeClick={handleNodeClick}
          onPaneClick={handlePaneClick}
          nodesDraggable={false}
          nodesConnectable={false}
          nodesFocusable={false}
          edgesFocusable={false}
          elementsSelectable={false}
          selectNodesOnDrag={false}
          elevateNodesOnSelect={false}
          panOnDrag
          panOnScroll={false}
          zoomOnScroll
          zoomOnPinch
          zoomOnDoubleClick={false}
          preventScrolling
          deleteKeyCode={null}
          selectionKeyCode={null}
          multiSelectionKeyCode={null}
          minZoom={MIN_ZOOM}
          maxZoom={MAX_ZOOM}
          fitView={false}
          proOptions={PRO_OPTIONS}
          style={{ background: 'transparent' }}
        >
          <Background
            variant={BackgroundVariant.Dots}
            gap={22}
            size={1}
            color="var(--k8s-dot)"
          />
        </ReactFlow>
        <TopoControls />
        <TopoTooltip nodeDataById={nodeDataById} containerRef={containerRef} />
      </div>
    </TopoStoreContext.Provider>
  )
}

export default function K8sTopologyGraph(props: K8sTopologyGraphProps) {
  return (
    <ReactFlowProvider>
      <K8sTopologyInner {...props} />
    </ReactFlowProvider>
  )
}
