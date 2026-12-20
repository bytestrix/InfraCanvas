// Shared resource filter/group definitions used by both the Canvas view
// (InfraCanvas) and the Canvas. Keeping one source of truth means the
// toolbar chips, counts and search behaviour never drift between modes.

export const FILTER_GROUPS = {
  k8s: {
    label: 'Kubernetes',
    color: '#6366f1',
    types: [
      'cluster', 'node', 'namespace',
      'deployment', 'statefulset', 'daemonset', 'job', 'cronjob',
      'k8s_service', 'ingress',
      // Pods live in the Kubernetes category, not a separate one. Splitting
      // them out meant the one chip a Kubernetes user clicks ("Kubernetes")
      // silently excluded the resource they were looking for.
      'pod',
    ],
  },
  docker: {
    label: 'Docker',
    color: '#10b981',
    types: ['container', 'container_runtime', 'image', 'image_group', 'volume', 'network'],
  },
  host: {
    label: 'Host',
    color: '#64748b',
    types: ['host'],
  },
  services: {
    label: 'Services',
    color: '#a855f7',
    types: ['service', 'process'],
  },
  storage: {
    label: 'Storage',
    color: '#f59e0b',
    types: ['pvc', 'pv', 'storageclass'],
  },
  events: {
    label: 'Events',
    color: '#ef4444',
    types: ['event'],
  },
} as const

export type FilterKey = keyof typeof FILTER_GROUPS

/** Toolbar order. `i === 4` draws the divider after Services. */
export const TOOLBAR_ORDER: FilterKey[] = ['k8s', 'docker', 'host', 'services', 'storage', 'events']

/** raw type → its FilterKey category, e.g. 'deployment' → 'k8s' */
export const TYPE_TO_CATEGORY: Record<string, FilterKey> = (() => {
  const map: Record<string, FilterKey> = {}
  for (const key of Object.keys(FILTER_GROUPS) as FilterKey[]) {
    for (const t of FILTER_GROUPS[key].types) map[t] = key
  }
  return map
})()

/** All node types covered by any filter chip (anything else is "other"). */
export const ALL_FILTER_TYPES: Set<string> = new Set(
  (Object.keys(FILTER_GROUPS) as FilterKey[]).flatMap((k) => [...FILTER_GROUPS[k].types]),
)

/** Human-friendly labels for raw graph node types. */
export const TYPE_LABELS: Record<string, string> = {
  cluster: 'Cluster',
  node: 'Node',
  namespace: 'Namespace',
  deployment: 'Deployment',
  statefulset: 'StatefulSet',
  daemonset: 'DaemonSet',
  job: 'Job',
  cronjob: 'CronJob',
  pod: 'Pod',
  k8s_service: 'Service',
  service: 'Service',
  ingress: 'Ingress',
  container: 'Container',
  host: 'Host',
  container_runtime: 'Container runtime',
  pvc: 'PersistentVolumeClaim',
  pv: 'PersistentVolume',
  storageclass: 'StorageClass',
  event: 'Event',
  image: 'Image',
  image_group: 'Image group',
  volume: 'Volume',
  network: 'Network',
  process: 'Process',
}

export function typeLabel(type: string): string {
  return TYPE_LABELS[type] ?? type.replace(/_/g, ' ').replace(/\b\w/g, (c) => c.toUpperCase())
}

/** Labels for the higher-level category hubs (Category grouping). */
export const CATEGORY_GROUPS: Array<{
  key: string
  label: string
  color: string
  iconType: string
  types: string[]
}> = [
  { key: 'platform', label: 'Kubernetes', color: '#3b82f6', iconType: 'cluster', types: ['cluster', 'node', 'namespace'] },
  { key: 'workloads', label: 'Workloads', color: '#0ea5e9', iconType: 'deployment', types: ['deployment', 'statefulset', 'daemonset', 'job', 'cronjob', 'replicaset'] },
  { key: 'pods', label: 'Pods', color: '#10b981', iconType: 'pod', types: ['pod'] },
  { key: 'networking', label: 'Networking', color: '#6366f1', iconType: 'k8s_service', types: ['k8s_service', 'ingress', 'network'] },
  { key: 'storage', label: 'Storage', color: '#f59e0b', iconType: 'pvc', types: ['pvc', 'pv', 'storageclass', 'volume'] },
  { key: 'events', label: 'Events', color: '#ef4444', iconType: 'event', types: ['event'] },
  { key: 'docker', label: 'Docker', color: '#2496ed', iconType: 'container', types: ['container', 'container_runtime'] },
  { key: 'host', label: 'Host', color: '#64748b', iconType: 'host', types: ['host'] },
  { key: 'services', label: 'Services', color: '#a855f7', iconType: 'service', types: ['service', 'process'] },
  { key: 'other', label: 'Other', color: '#94a3b8', iconType: 'unknown', types: [] },
]

/**
 * Kubernetes-native resource-type groups used by the Canvas "Categories"
 * grouping and the cluster Overview topology. Each entry becomes one type
 * hub whose children are the matching resources.
 */
export const K8S_TYPE_GROUPS: Array<{
  key: string
  label: string
  color: string
  iconType: string
  types: string[]
}> = [
  { key: 'nodes', label: 'K8s Nodes', color: '#3b82f6', iconType: 'node', types: ['node'] },
  { key: 'namespaces', label: 'Namespaces', color: '#818cf8', iconType: 'namespace', types: ['namespace'] },
  { key: 'volumes', label: 'Volumes', color: '#f59e0b', iconType: 'volume', types: ['pvc', 'pv', 'volume'] },
  { key: 'deployments', label: 'Deployments', color: '#0ea5e9', iconType: 'deployment', types: ['deployment'] },
  { key: 'statefulsets', label: 'StatefulSets', color: '#0ea5e9', iconType: 'statefulset', types: ['statefulset'] },
  { key: 'daemonsets', label: 'DaemonSets', color: '#0ea5e9', iconType: 'daemonset', types: ['daemonset'] },
  { key: 'services', label: 'Services', color: '#6366f1', iconType: 'k8s_service', types: ['k8s_service'] },
  { key: 'ingresses', label: 'Ingresses', color: '#6366f1', iconType: 'ingress', types: ['ingress'] },
  { key: 'jobs', label: 'Jobs', color: '#22c55e', iconType: 'job', types: ['job'] },
  { key: 'cronjobs', label: 'CronJobs', color: '#22c55e', iconType: 'cronjob', types: ['cronjob'] },
  { key: 'pods', label: 'Pods', color: '#10b981', iconType: 'pod', types: ['pod'] },
]

const TYPE_TO_CATEGORY_GROUP: Record<string, string> = (() => {
  const map: Record<string, string> = {}
  for (const g of CATEGORY_GROUPS) for (const t of g.types) map[t] = g.key
  return map
})()

export function resourceCategoryGroup(type: string): string {
  return TYPE_TO_CATEGORY_GROUP[type] ?? 'other'
}
