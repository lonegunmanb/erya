import { mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import GraphCanvas from './GraphCanvas.vue'
import type { GraphPreviewResp } from './graphApi'
import { buildInitialLayout } from './layoutEngine'

const mounted: VueWrapper[] = []

function sampleLayout() {
  const preview: GraphPreviewResp = {
    root_entity_id: 'root',
    nodes: [
      { entity_id: 'root', label: 'Root', visible_spaces: ['/t'], total_degree: 1 },
      { entity_id: 'far', label: 'Far', visible_spaces: ['/t'], total_degree: 1 },
    ],
    edges: [
      {
        space_path: '/t',
        from_entity: 'root',
        to_entity: 'far',
        predicate: 'rel',
        link_id: 'link-0',
        link_status: 'ACTIVE',
      },
    ],
    standalone_claims: [],
    observations: [],
  }
  return buildInitialLayout(preview)
}

function worldAt(transform: { scale: number; x: number; y: number }, px: number, py: number) {
  return {
    x: (px - transform.x) / transform.scale,
    y: (py - transform.y) / transform.scale,
  }
}

afterEach(() => {
  for (const wrapper of mounted.splice(0)) wrapper.unmount()
  document.body.innerHTML = ''
})

describe('GraphCanvas wheel zoom anchoring', () => {
  it('keeps the world point under an off-center pointer stable across zoom in/out and after pan', async () => {
    const wrapper = mount(GraphCanvas, {
      props: { layout: sampleLayout(), width: 1000, height: 700 },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    const svg = wrapper.get('[data-testid="graph-canvas"]')

    const px = 260
    const py = 520
    const before = { ...(wrapper.vm.transform as { scale: number; x: number; y: number }) }
    const anchoredBefore = worldAt(before, px, py)

    await svg.trigger('wheel', { deltaY: -100, clientX: px, clientY: py })
    const zoomedIn = { ...(wrapper.vm.transform as { scale: number; x: number; y: number }) }
    expect(zoomedIn.scale).toBeGreaterThan(before.scale)
    const anchoredIn = worldAt(zoomedIn, px, py)
    expect(anchoredIn.x).toBeCloseTo(anchoredBefore.x, 6)
    expect(anchoredIn.y).toBeCloseTo(anchoredBefore.y, 6)

    await svg.trigger('wheel', { deltaY: 100, clientX: px, clientY: py })
    const zoomedOut = { ...(wrapper.vm.transform as { scale: number; x: number; y: number }) }
    const anchoredOut = worldAt(zoomedOut, px, py)
    expect(anchoredOut.x).toBeCloseTo(anchoredIn.x, 6)
    expect(anchoredOut.y).toBeCloseTo(anchoredIn.y, 6)

    await wrapper.get('.graph-canvas__bg').trigger('pointerdown', {
      button: 0,
      clientX: 400,
      clientY: 300,
    })
    window.dispatchEvent(new MouseEvent('pointermove', { clientX: 460, clientY: 344 }))
    window.dispatchEvent(new MouseEvent('pointerup', { clientX: 460, clientY: 344 }))
    const panned = { ...(wrapper.vm.transform as { scale: number; x: number; y: number }) }
    expect(panned.x).not.toBe(zoomedOut.x)
    expect(panned.y).not.toBe(zoomedOut.y)

    const px2 = 610
    const py2 = 180
    const anchorBefore2 = worldAt(panned, px2, py2)
    await svg.trigger('wheel', { deltaY: -100, clientX: px2, clientY: py2 })
    const afterPanZoom = { ...(wrapper.vm.transform as { scale: number; x: number; y: number }) }
    const anchorAfter2 = worldAt(afterPanZoom, px2, py2)
    expect(anchorAfter2.x).toBeCloseTo(anchorBefore2.x, 6)
    expect(anchorAfter2.y).toBeCloseTo(anchorBefore2.y, 6)
  })

  it('tracks free 1:1 world coordinates during node drag and emits drop payload on drag-end', async () => {
    const layout = sampleLayout()
    const wrapper = mount(GraphCanvas, {
      props: {
        layout,
        width: 1000,
        height: 700,
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)

    const svg = wrapper.get('[data-testid="graph-canvas"]')
    vi.spyOn(svg.element, 'getBoundingClientRect').mockReturnValue({
      x: 0,
      y: 0,
      left: 0,
      top: 0,
      right: 500,
      bottom: 350,
      width: 500,
      height: 350,
      toJSON: () => ({}),
    } as DOMRect)

    const rootNode = layout.nodes['root']
    const scaleBefore = (wrapper.vm.transform as { scale: number }).scale
    const nodeEl = wrapper.get('[data-testid="graph-node-root"]')

    await nodeEl.trigger('pointerdown', { button: 0, clientX: 250, clientY: 175 })
    window.dispatchEvent(new MouseEvent('pointermove', { clientX: 300, clientY: 200 }))
    window.dispatchEvent(new MouseEvent('pointerup', { clientX: 300, clientY: 200 }))

    const dragEvents = wrapper.emitted('drag-node')
    expect(dragEvents).toBeTruthy()
    const moved = dragEvents![dragEvents!.length - 1][0] as { nodeId: string; x: number; y: number }
    // rect is 500x350 vs canvas 1000x700 -> scaleX=0.5, scaleY=0.5 -> +50px client = +100 canvas units
    expect(moved.nodeId).toBe('root')
    expect(moved.x).toBeCloseTo(rootNode.x + 100 / scaleBefore, 4)
    expect(moved.y).toBeCloseTo(rootNode.y + 50 / scaleBefore, 4)

    const endEvents = wrapper.emitted('drag-end')
    expect(endEvents).toBeTruthy()
    const ended = endEvents![endEvents!.length - 1][0] as {
      nodeId: string
      x: number
      y: number
      moved: boolean
    }
    expect(ended.nodeId).toBe('root')
    expect(ended.moved).toBe(true)
    expect(ended.x).toBeCloseTo(moved.x, 6)
    expect(ended.y).toBeCloseTo(moved.y, 6)
  })
})
