import { mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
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
})
