import type { GraphNode } from '@/types'

/** Cluster display name used as the Kubernetes root hub subtitle. */
export function kubernetesRootSubtitle(nodes: GraphNode[]): string {
  const cluster = nodes.find((n) => n.type === 'cluster' && !!n.label)
  if (cluster) return cluster.label
  const ns = nodes.filter((n) => n.type === 'namespace').length
  if (ns > 0) return `${ns} namespace${ns === 1 ? '' : 's'}`
  const pods = nodes.filter((n) => n.type === 'pod').length
  if (pods > 0) return `${pods} pod${pods === 1 ? '' : 's'}`
  return 'Kubernetes cluster'
}
