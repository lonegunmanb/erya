export interface MemberPermissionRow {
  subjectId: string
  permMask: number
  sourceLabel: string
  blocked: boolean
  directMask?: number
  inheritedMask?: number
}

export interface AgentPermissionRow {
  agentId: string
  ceilingMask: number
  effectiveMask: number
  scopePaths?: string[]
  mountedHere?: boolean
  conditional?: boolean
}
