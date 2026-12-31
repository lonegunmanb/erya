import type { OverlayApi, OverlayItemOp } from '../../api/overlay'

/** Minimal Slice 101 seam for replacing the server's complete working buffer. */
export class OverlayUndoStack {
  readonly undoStack: OverlayItemOp[] = []
  readonly redoStack: OverlayItemOp[] = []
  workingOps: OverlayItemOp[] = []
  workingCount = 0

  constructor(
    private readonly api: Pick<OverlayApi, 'discardOverlayWorking' | 'putOverlayWorking'>,
    private readonly overlayId: string,
  ) {}

  async syncWorkingOps(ops: OverlayItemOp[]): Promise<void> {
    this.workingOps = [...ops]
    this.workingCount = ops.length
    await this.api.discardOverlayWorking(this.overlayId)
    if (ops.length > 0) await this.api.putOverlayWorking(this.overlayId, ops)
  }

  reset(): void {
    this.undoStack.length = 0
    this.redoStack.length = 0
    this.workingOps = []
    this.workingCount = 0
  }
}
