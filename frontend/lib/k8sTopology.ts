// Deterministic radial topology for the Kubernetes cluster Overview.
//
// Pure functions only: no React, no timers, no randomness. The same graph
// always produces the same node/edge positions, independent of input order.
//
// Shape (inside → outside):
//   Kubernetes root hub (cluster name as subtitle)
//     → group hubs: Core resources / Workloads / Jobs & Pods
//       → type hubs: K8s Nodes, Namespaces, Volumes, Deployments, …
//         → matching resource leaves on concentric arcs behind each type.
//
// Angular space is split between the present resource types (a minimum wedge
// keeps type labels legible; the rest is shared by resource count). Each
// type's resources fill that wedge ring by ring so leaves never overlap.

import type { Edge, Node } from 'reactflow'
import type { GraphNode, NodeHealth } from '@/types'
import { K8S_TYPE_GROUPS } from './filters'
import { kubernetesRootSubtitle } from './networkLayout'

// ─── Public types ───────────────────────────────────────────────────────────

export type TopoKind = 'root' | 'group' | 'type' | 'resource'
export type TopoLabelSide = 'right' | 'left' | 'top' | 'bottom'

export interface TopoHealthCounts {
  healthy: number
  degraded: number
  unhealthy: number
  unknown: number
}

export interface K8sTopoNodeData {
  kind: TopoKind
  label: string
  subtitle?: string
  count?: number
  health?: NodeHealth
  healthCounts?: TopoHealthCounts
  color: string
  iconType: string
  radius: number
  /** React Flow id of the parent hub (null for the root). */
  parentId: string | null
  /** Group hub this node belongs to (null for root and group hubs). */
  groupId: string | null
  groupKey?: string
  typeKey?: string
  resourceId?: string
  /** Original resource type / namespace (resource leaves only). */
  resourceType?: string
  namespace?: string
  labelSide: TopoLabelSide
}

export interface K8sTopoEdgeData {
  kind: 'root' | 'group' | 'leaf'
  color: string
  sourceId: string
  targetId: string
  sourceRadius: number
  targetRadius: number
  /** Group hub id this edge belongs to (for group hover highlighting). */
  groupId?: string
}

export interface K8sTopologyPoint {
  x: number
  y: number
  radius: number
}

export interface K8sTopologyTypeInfo {
  key: string
  label: string
  color: string
  iconType: string
  groupKey: string
  count: number
  resources: GraphNode[]
}

export interface K8sTopologyGroupInfo {
  key: string
  label: string
  color: string
  iconType: string
  typeKeys: string[]
  count: number
  resources: GraphNode[]
}

export interface K8sTopologyLayout {
  nodes: Node<K8sTopoNodeData>[]
  edges: Edge<K8sTopoEdgeData>[]
  positions: Map<string, K8sTopologyPoint>
  types: K8sTopologyTypeInfo[]
  groups: K8sTopologyGroupInfo[]
  stats: { resourceCount: number; typeCount: number; groupCount: number }
  clusterName: string
}

// ─── Constants ──────────────────────────────────────────────────────────────

export const TOPO_ROOT_RADIUS = 44
export const TOPO_GROUP_RADIUS = 28
export const TOPO_TYPE_RADIUS = 20
export const TOPO_LEAF_RADIUS = 8.5

export const TOPO_R_GROUP = 165
export const TOPO_R_TYPE = 370
export const TOPO_R_LEAF_START = 560
export const TOPO_LEAF_RING_STEP = 34
export const TOPO_LEAF_SPACING = 23

/** Max inverse zoom the topology DOM writes at the near bucket (>= 0.95). */
export const TOPO_LEAF_LABEL_INV = 1.1

/** Minimum angular wedge per resource type (degrees). */
export const TOPO_MIN_TYPE_DEG = 26

export const TOPO_ROOT_ID = 'topo:k8s'
export const TOPO_GROUP_ID_PREFIX = 'topo:group:'
export const TOPO_TYPE_ID_PREFIX = 'topo:type:'

export const TOPO_ROOT_COLOR = '#326ce5'

interface GroupSpec {
  key: string
  label: string
  color: string
  iconType: string
  types: string[]
}

/** Overview group hubs, in clockwise order from the top of the ring. */
export const K8S_OVERVIEW_GROUPS: GroupSpec[] = [
  { key: 'core', label: 'Core resources', color: '#3b82f6', iconType: 'cluster', types: ['nodes', 'namespaces', 'volumes'] },
  { key: 'workloads', label: 'Workloads', color: '#0ea5e9', iconType: 'deployment', types: ['deployments', 'statefulsets', 'daemonsets', 'services', 'ingresses'] },
  { key: 'jobs', label: 'Jobs & Pods', color: '#10b981', iconType: 'pod', types: ['jobs', 'cronjobs', 'pods'] },
]

const TYPE_SPEC_BY_KEY = new Map(K8S_TYPE_GROUPS.map((g) => [g.key, g]))

// ─── Helpers ────────────────────────────────────────────────────────────────

function sortedResources(list: GraphNode[]): GraphNode[] {
  return [...list].sort((a, b) => {
    if (a.label !== b.label) return a.label < b.label ? -1 : 1
    return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
  })
}

function countHealth(list: GraphNode[]): TopoHealthCounts {
  const hc: TopoHealthCounts = { healthy: 0, degraded: 0, unhealthy: 0, unknown: 0 }
  for (const n of list) {
    if (n.health === 'healthy') hc.healthy++
    else if (n.health === 'degraded') hc.degraded++
    else if (n.health === 'unhealthy') hc.unhealthy++
    else hc.unknown++
  }
  return hc
}

function dominantHealth(hc: TopoHealthCounts): NodeHealth {
  if (hc.unhealthy > 0) return 'unhealthy'
  if (hc.degraded > 0) return 'degraded'
  if (hc.healthy > 0 && hc.unknown === 0 && hc.degraded === 0) return 'healthy'
  if (hc.healthy > 0) return 'healthy'
  return 'unknown'
}

function statusSubtitle(hc: TopoHealthCounts, count: number, typeKey?: string): string {
  if (typeKey === 'nodes') return `${hc.healthy}/${count} ready`
  const parts: string[] = []
  if (hc.healthy > 0) parts.push(`${hc.healthy} healthy`)
  if (hc.degraded > 0) parts.push(`${hc.degraded} degraded`)
  if (hc.unhealthy > 0) parts.push(`${hc.unhealthy} unhealthy`)
  if (hc.unknown > 0) parts.push(`${hc.unknown} unknown`)
  if (parts.length > 2) {
    // Keep the second line compact: healthy count + non-healthy summary.
    const bad = hc.degraded + hc.unhealthy
    if (hc.healthy > 0 && bad > 0 && hc.unknown === 0) {
      const tail: string[] = []
      if (hc.unhealthy > 0) tail.push(`${hc.unhealthy} unhealthy`)
      if (hc.degraded > 0) tail.push(`${hc.degraded} degraded`)
      return `${hc.healthy} healthy · ${tail.join(' · ')}`
    }
  }
  return parts.join(' · ') || `${count} total`
}

/** Outward-facing label side for a node sitting at `angle` radians. */
function labelSideForAngle(angle: number): TopoLabelSide {
  // Normalise to (-π, π]. 0 = right, π/2 = bottom, π = left, -π/2 = top.
  let a = angle % (Math.PI * 2)
  if (a > Math.PI) a -= Math.PI * 2
  if (a < -Math.PI) a += Math.PI * 2
  const deg = (a * 180) / Math.PI
  // Left-side labels start lower than top labels so the two group labels on
  // the upper-left never collide at the fitted zoom level.
  if (deg > -40 && deg <= 40) return 'right'
  if (deg > 40 && deg <= 100) return 'bottom'
  if (deg > 100 || deg <= -125) return 'left'
  return 'top'
}

interface TopoRect {
  x: number
  y: number
  w: number
  h: number
}

function topoLeafLabelSize(label: string): { w: number; h: number } {
  const textW = Math.min(200, Math.ceil(label.length * 6.6))
  return { w: textW + 14, h: 20 }
}

function topoHubLabelSize(
  label: string,
  subtitle: string | undefined,
  count: number | undefined,
): { w: number; h: number } {
  const titleW = Math.min(190, Math.ceil(label.length * 7.2))
  const countW = typeof count === 'number' ? Math.max(24, Math.ceil(String(count).length * 6) + 16) : 0
  const headW = titleW + (countW ? countW + 5 : 0)
  const subW = subtitle ? Math.min(190, Math.ceil(subtitle.length * 6.0)) : 0
  return { w: Math.max(headW, subW) + 18, h: subtitle ? 40 : 26 }
}

function topoLabelRectAt(
  cx: number,
  cy: number,
  radius: number,
  side: TopoLabelSide,
  size: { w: number; h: number },
  inv: number,
  gap: number,
): TopoRect {
  const w = size.w * inv
  const h = size.h * inv
  switch (side) {
    case 'left':
      return { x: cx - radius - gap - w, y: cy - h / 2, w, h }
    case 'top':
      return { x: cx - w / 2, y: cy - radius - gap - h, w, h }
    case 'bottom':
      return { x: cx - w / 2, y: cy + radius + gap, w, h }
    default:
      return { x: cx + radius + gap, y: cy - h / 2, w, h }
  }
}

function topoRectsOverlap(a: TopoRect, b: TopoRect, margin = 0): boolean {
  return (
    a.x - margin < b.x + b.w &&
    a.x + a.w + margin > b.x &&
    a.y - margin < b.y + b.h &&
    a.y + a.h + margin > b.y
  )
}

function topoCircleRectOverlap(cx: number, cy: number, radius: number, r: TopoRect, margin = 0): boolean {
  const nx = Math.max(r.x, Math.min(cx, r.x + r.w))
  const ny = Math.max(r.y, Math.min(cy, r.y + r.h))
  const dx = cx - nx
  const dy = cy - ny
  const rr = radius + margin
  return dx * dx + dy * dy < rr * rr
}

function topoLeafSideOrder(angle: number): TopoLabelSide[] {
  const preferred = labelSideForAngle(angle)
  const all: TopoLabelSide[] = ['right', 'bottom', 'left', 'top']
  return [preferred, ...all.filter((s) => s !== preferred)]
}

// ─── Layout ─────────────────────────────────────────────────────────────────

interface PresentType {
  spec: { key: string; label: string; color: string; iconType: string; types: string[] }
  groupKey: string
  resources: GraphNode[]
  hc: TopoHealthCounts
  start: number
  end: number
  mid: number
}

export function computeK8sTopology(nodes: GraphNode[], clusterNameOverride?: string | null): K8sTopologyLayout {
  // 1. Collect matching resources per type, in stable group/type order.
  const present: PresentType[] = []
  for (const group of K8S_OVERVIEW_GROUPS) {
    for (const typeKey of group.types) {
      const spec = TYPE_SPEC_BY_KEY.get(typeKey)
      if (!spec) continue
      const typeSet = new Set(spec.types)
      const resources = sortedResources(nodes.filter((n) => typeSet.has(n.type)))
      if (resources.length === 0) continue
      present.push({
        spec,
        groupKey: group.key,
        resources,
        hc: countHealth(resources),
        start: 0,
        end: 0,
        mid: 0,
      })
    }
  }

  const positions = new Map<string, K8sTopologyPoint>()
  const rfNodes: Node<K8sTopoNodeData>[] = []
  const rfEdges: Edge<K8sTopoEdgeData>[] = []
  const clusterName = clusterNameOverride?.trim() || kubernetesRootSubtitle(nodes)

  if (present.length === 0) {
    return {
      nodes: rfNodes,
      edges: rfEdges,
      positions,
      types: [],
      groups: [],
      stats: { resourceCount: 0, typeCount: 0, groupCount: 0 },
      clusterName,
    }
  }

  const totalResources = present.reduce((s, p) => s + p.resources.length, 0)

  // 2. Allocate angular wedges: every type gets a minimum wedge, the
  //    remainder is shared proportionally to its resource count.
  const nTypes = present.length
  const baseDeg = Math.min(TOPO_MIN_TYPE_DEG, 300 / nTypes)
  const extraDeg = 360 - baseDeg * nTypes
  let cursor = -Math.PI / 2 // start at 12 o'clock, go clockwise
  for (const p of present) {
    const deg = baseDeg + (extraDeg * p.resources.length) / totalResources
    p.start = cursor
    cursor += (deg * Math.PI) / 180
    p.end = cursor
    p.mid = (p.start + p.end) / 2
  }
  // Absorb floating-point drift so the last wedge closes the circle exactly.
  if (present.length > 0) {
    const last = present[present.length - 1]
    last.end = -Math.PI / 2 + Math.PI * 2
    last.mid = (last.start + last.end) / 2
  }

  // 3. Build group specs from their present types (contiguous wedges).
  interface PresentGroup {
    spec: GroupSpec
    start: number
    end: number
    mid: number
    types: PresentType[]
    resources: GraphNode[]
    hc: TopoHealthCounts
  }
  const groups: PresentGroup[] = []
  for (const groupSpec of K8S_OVERVIEW_GROUPS) {
    const types = present.filter((p) => p.groupKey === groupSpec.key)
    if (types.length === 0) continue
    const resources = types.flatMap((t) => t.resources)
    groups.push({
      spec: groupSpec,
      start: types[0].start,
      end: types[types.length - 1].end,
      mid: 0,
      types,
      resources,
      hc: countHealth(resources),
    })
  }
  for (const g of groups) {
    g.mid = (g.start + g.end) / 2
  }

  const addNode = (
    id: string,
    cx: number,
    cy: number,
    radius: number,
    data: K8sTopoNodeData,
  ) => {
    positions.set(id, { x: cx, y: cy, radius })
    placedNodes.push({ x: cx, y: cy, r: radius })
    rfNodes.push({
      id,
      type: 'k8sTopo',
      position: { x: cx - radius, y: cy - radius },
      data,
      draggable: false,
      selectable: false,
      connectable: false,
    })
  }
  const addEdge = (
    sourceId: string,
    targetId: string,
    kind: K8sTopoEdgeData['kind'],
    color: string,
    sourceRadius: number,
    targetRadius: number,
    groupId: string,
  ) => {
    rfEdges.push({
      id: `topo:e:${sourceId}->${targetId}`,
      source: sourceId,
      target: targetId,
      type: 'k8sTopoEdge',
      data: { kind, color, sourceId, targetId, sourceRadius, targetRadius, groupId },
    })
  }

  // Occupied world-space for collision-free zoomed-in leaf labels. Every hub
  // label is reserved at the near-zoom inverse scale, and leaf positions are
  // only committed together with a label slot that clears all nodes and labels.
  const placedNodes: Array<{ x: number; y: number; r: number }> = []
  const placedLabels: TopoRect[] = []
  const reserveHubLabel = (
    cx: number,
    cy: number,
    radius: number,
    side: TopoLabelSide,
    label: string,
    subtitle: string | undefined,
    count: number,
  ) => {
    const size = topoHubLabelSize(label, subtitle, count)
    placedLabels.push(topoLabelRectAt(cx, cy, radius, side, size, TOPO_LEAF_LABEL_INV, 8))
  }

  // 4. Root hub at the origin.
  addNode(TOPO_ROOT_ID, 0, 0, TOPO_ROOT_RADIUS, {
    kind: 'root',
    label: 'Kubernetes',
    subtitle: clusterName,
    count: totalResources,
    healthCounts: countHealth(present.flatMap((p) => p.resources)),
    health: dominantHealth(countHealth(present.flatMap((p) => p.resources))),
    color: TOPO_ROOT_COLOR,
    iconType: 'cluster',
    radius: TOPO_ROOT_RADIUS,
    parentId: null,
    groupId: null,
    labelSide: 'right',
  })

  reserveHubLabel(0, 0, TOPO_ROOT_RADIUS, 'right', 'Kubernetes', clusterName, totalResources)

  // 5. Group hubs on the middle ring.
  for (const g of groups) {
    const gid = `${TOPO_GROUP_ID_PREFIX}${g.spec.key}`
    const cx = Math.cos(g.mid) * TOPO_R_GROUP
    const cy = Math.sin(g.mid) * TOPO_R_GROUP
    addNode(gid, cx, cy, TOPO_GROUP_RADIUS, {
      kind: 'group',
      label: g.spec.label,
      subtitle: `${g.resources.length} resources · ${g.types.length} types`,
      count: g.resources.length,
      healthCounts: g.hc,
      health: dominantHealth(g.hc),
      color: g.spec.color,
      iconType: g.spec.iconType,
      radius: TOPO_GROUP_RADIUS,
      parentId: TOPO_ROOT_ID,
      groupId: gid,
      groupKey: g.spec.key,
      labelSide: labelSideForAngle(g.mid),
    })
    reserveHubLabel(
      cx,
      cy,
      TOPO_GROUP_RADIUS,
      labelSideForAngle(g.mid),
      g.spec.label,
      `${g.resources.length} resources · ${g.types.length} types`,
      g.resources.length,
    )
    addEdge(TOPO_ROOT_ID, gid, 'root', g.spec.color, TOPO_ROOT_RADIUS, TOPO_GROUP_RADIUS, gid)
  }

  // 6. Type hubs + their resource leaves.
  const typeInfos: K8sTopologyTypeInfo[] = []
  for (const p of present) {
    const gid = `${TOPO_GROUP_ID_PREFIX}${p.groupKey}`
    const tid = `${TOPO_TYPE_ID_PREFIX}${p.spec.key}`
    const tx = Math.cos(p.mid) * TOPO_R_TYPE
    const ty = Math.sin(p.mid) * TOPO_R_TYPE
    addNode(tid, tx, ty, TOPO_TYPE_RADIUS, {
      kind: 'type',
      label: p.spec.label,
      subtitle: statusSubtitle(p.hc, p.resources.length, p.spec.key),
      count: p.resources.length,
      healthCounts: p.hc,
      health: dominantHealth(p.hc),
      color: p.spec.color,
      iconType: p.spec.iconType,
      radius: TOPO_TYPE_RADIUS,
      parentId: gid,
      groupId: gid,
      groupKey: p.groupKey,
      typeKey: p.spec.key,
      labelSide: labelSideForAngle(p.mid),
    })
    reserveHubLabel(
      tx,
      ty,
      TOPO_TYPE_RADIUS,
      labelSideForAngle(p.mid),
      p.spec.label,
      statusSubtitle(p.hc, p.resources.length, p.spec.key),
      p.resources.length,
    )
    addEdge(gid, tid, 'group', p.spec.color, TOPO_GROUP_RADIUS, TOPO_TYPE_RADIUS, gid)

    typeInfos.push({
      key: p.spec.key,
      label: p.spec.label,
      color: p.spec.color,
      iconType: p.spec.iconType,
      groupKey: p.groupKey,
      count: p.resources.length,
      resources: p.resources,
    })

    // Fill the type's wedge on concentric rings, inner ring first. Each leaf
    // is only placed when both its circle and its outward-first label rect are
    // free of every previously placed node and label. Leaves that cannot fit a
    // ring (usually near top/bottom where wide labels collide) roll to the
    // next ring, which gives them more arc length without widening the wedge.
    const wedge = Math.max(1e-6, p.end - p.start)
    let remaining = [...p.resources]
    let ring = 0
    while (remaining.length > 0 && ring < 400) {
      const radius = TOPO_R_LEAF_START + ring * TOPO_LEAF_RING_STEP
      const arc = wedge * radius
      // Leave half a spacing clear on both wedge edges so neighbours never touch.
      const capacity = Math.max(1, Math.floor((arc - TOPO_LEAF_SPACING) / TOPO_LEAF_SPACING) + 1)
      const take = Math.min(capacity, remaining.length)
      const nextRemaining: GraphNode[] = []
      for (let j = 0; j < remaining.length; j++) {
        if (j >= take) {
          nextRemaining.push(remaining[j])
          continue
        }
        const res = remaining[j]
        const angle = p.start + (wedge * (j + 0.5)) / take
        const lx = Math.cos(angle) * radius
        const ly = Math.sin(angle) * radius

        const nodeBlocked =
          placedNodes.some((c) => Math.hypot(lx - c.x, ly - c.y) < TOPO_LEAF_RADIUS + c.r + 0.5) ||
          placedLabels.some((r) => topoCircleRectOverlap(lx, ly, TOPO_LEAF_RADIUS, r, 1))
        if (nodeBlocked) {
          nextRemaining.push(res)
          continue
        }

        const size = topoLeafLabelSize(res.label)
        let side: TopoLabelSide | null = null
        let rect: TopoRect | null = null
        for (const candidate of topoLeafSideOrder(angle)) {
          const candidateRect = topoLabelRectAt(
            lx,
            ly,
            TOPO_LEAF_RADIUS,
            candidate,
            size,
            TOPO_LEAF_LABEL_INV,
            6,
          )
          const hitsNode = placedNodes.some((c) =>
            topoCircleRectOverlap(c.x, c.y, c.r, candidateRect, 2),
          )
          if (hitsNode) continue
          if (placedLabels.some((r) => topoRectsOverlap(candidateRect, r, 2))) continue
          side = candidate
          rect = candidateRect
          break
        }
        if (!side || !rect) {
          nextRemaining.push(res)
          continue
        }

        addNode(res.id, lx, ly, TOPO_LEAF_RADIUS, {
          kind: 'resource',
          label: res.label,
          health: res.health,
          color: p.spec.color,
          iconType: p.spec.iconType,
          radius: TOPO_LEAF_RADIUS,
          parentId: tid,
          groupId: gid,
          groupKey: p.groupKey,
          typeKey: p.spec.key,
          resourceId: res.id,
          resourceType: res.type,
          namespace: typeof res.metadata?.namespace === 'string' ? res.metadata.namespace : undefined,
          labelSide: side,
        })
        placedLabels.push(rect)
        addEdge(tid, res.id, 'leaf', p.spec.color, TOPO_TYPE_RADIUS, TOPO_LEAF_RADIUS, gid)
      }
      remaining = nextRemaining
      ring += 1
    }
    // Pathological graphs fall back to deterministic outer spokes rather than
    // dropping resources from the topology.
    if (remaining.length > 0) {
      const radius = TOPO_R_LEAF_START + ring * TOPO_LEAF_RING_STEP
      for (let j = 0; j < remaining.length; j++) {
        const res = remaining[j]
        const angle = p.start + (wedge * (j + 0.5)) / remaining.length
        const lx = Math.cos(angle) * radius
        const ly = Math.sin(angle) * radius
        addNode(res.id, lx, ly, TOPO_LEAF_RADIUS, {
          kind: 'resource',
          label: res.label,
          health: res.health,
          color: p.spec.color,
          iconType: p.spec.iconType,
          radius: TOPO_LEAF_RADIUS,
          parentId: tid,
          groupId: gid,
          groupKey: p.groupKey,
          typeKey: p.spec.key,
          resourceId: res.id,
          resourceType: res.type,
          namespace: typeof res.metadata?.namespace === 'string' ? res.metadata.namespace : undefined,
          labelSide: labelSideForAngle(angle),
        })
        addEdge(tid, res.id, 'leaf', p.spec.color, TOPO_TYPE_RADIUS, TOPO_LEAF_RADIUS, gid)
      }
    }
  }

  const groupInfos: K8sTopologyGroupInfo[] = groups.map((g) => ({
    key: g.spec.key,
    label: g.spec.label,
    color: g.spec.color,
    iconType: g.spec.iconType,
    typeKeys: g.types.map((t) => t.spec.key),
    count: g.resources.length,
    resources: g.resources,
  }))

  return {
    nodes: rfNodes,
    edges: rfEdges,
    positions,
    types: typeInfos,
    groups: groupInfos,
    stats: { resourceCount: totalResources, typeCount: present.length, groupCount: groups.length },
    clusterName,
  }
}
