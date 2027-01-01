import { beforeEach, describe, expect, it } from 'vitest'
import { createMemoryStorage } from './setup'

describe('localStorage in-memory test shim', () => {
  beforeEach(() => {
    localStorage.clear()
  })

  it('supports getItem, setItem, removeItem, and clear deterministically', () => {
    expect(localStorage.getItem('missing')).toBeNull()

    localStorage.setItem('erya.draft', 'first')
    localStorage.setItem('erya.rescue', 'second')
    expect(localStorage.getItem('erya.draft')).toBe('first')
    expect(localStorage.getItem('erya.rescue')).toBe('second')
    expect(localStorage.length).toBe(2)
    expect(localStorage.key(0)).toBe('erya.draft')
    expect(Object.keys(localStorage)).toEqual(['erya.draft', 'erya.rescue'])

    localStorage.removeItem('erya.draft')
    expect(localStorage.getItem('erya.draft')).toBeNull()
    expect(localStorage.getItem('erya.rescue')).toBe('second')
    expect(localStorage.length).toBe(1)

    localStorage.clear()
    expect(localStorage.getItem('erya.rescue')).toBeNull()
    expect(localStorage.length).toBe(0)
    expect(localStorage.key(0)).toBeNull()
  })

  it('shares one in-memory store between bare localStorage and window.localStorage', () => {
    expect(window.localStorage).toBe(localStorage)

    localStorage.setItem('shared', 'value')
    expect(window.localStorage.getItem('shared')).toBe('value')

    window.localStorage.setItem('from-window', 'value')
    expect(localStorage.getItem('from-window')).toBe('value')

    window.localStorage.removeItem('shared')
    expect(localStorage.getItem('shared')).toBeNull()
    localStorage.clear()
    expect(window.localStorage.length).toBe(0)
  })

  it('isolates fresh storage instances from each other and from the test global', () => {
    const first = createMemoryStorage()
    const second = createMemoryStorage()

    first.setItem('isolated', '1')
    expect(first.getItem('isolated')).toBe('1')
    expect(second.getItem('isolated')).toBeNull()
    expect(localStorage.getItem('isolated')).toBeNull()

    first.setItem('coerced', 42 as unknown as string)
    expect(first.getItem('coerced')).toBe('42')
  })
})
