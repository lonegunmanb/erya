interface JsdomHost {
  jsdom?: {
    window?: {
      localStorage?: Storage
      sessionStorage?: Storage
    }
  }
}

const STORAGE_GLOBALS = ['localStorage', 'sessionStorage'] as const

export function createMemoryStorage(): Storage {
  const data = new Map<string, string>()
  const target: Record<PropertyKey, unknown> = {}

  Object.defineProperties(target, {
    length: {
      get: () => data.size,
      enumerable: false,
      configurable: true,
    },
    key: {
      value: (index: number): string | null => {
        const keys = Array.from(data.keys())
        return index >= 0 && index < keys.length ? keys[index] : null
      },
      enumerable: false,
      configurable: true,
    },
    getItem: {
      value: (key: string): string | null => {
        const normalized = String(key)
        return data.has(normalized) ? (data.get(normalized) as string) : null
      },
      enumerable: false,
      configurable: true,
    },
    setItem: {
      value: (key: string, value: string): void => {
        data.set(String(key), String(value))
      },
      enumerable: false,
      configurable: true,
    },
    removeItem: {
      value: (key: string): void => {
        data.delete(String(key))
      },
      enumerable: false,
      configurable: true,
    },
    clear: {
      value: (): void => {
        data.clear()
      },
      enumerable: false,
      configurable: true,
    },
  })

  return new Proxy(target as unknown as Storage, {
    get(storage, property, receiver) {
      if (typeof property === 'string' && !(property in storage)) {
        return data.get(property)
      }
      return Reflect.get(storage, property, receiver)
    },
    set(storage, property, value) {
      if (typeof property === 'string' && !(property in storage)) {
        data.set(property, String(value))
        return true
      }
      return Reflect.set(storage, property, value)
    },
    has(storage, property) {
      if (typeof property === 'string' && data.has(property)) {
        return true
      }
      return Reflect.has(storage, property)
    },
    deleteProperty(storage, property) {
      if (typeof property === 'string' && !(property in storage)) {
        data.delete(property)
        return true
      }
      return Reflect.deleteProperty(storage, property)
    },
    ownKeys(storage) {
      return Array.from(new Set([...Reflect.ownKeys(storage), ...data.keys()]))
    },
    getOwnPropertyDescriptor(storage, property) {
      if (typeof property === 'string' && !(property in storage) && data.has(property)) {
        return {
          configurable: true,
          enumerable: true,
          writable: true,
          value: data.get(property),
        }
      }
      return Reflect.getOwnPropertyDescriptor(storage, property)
    },
  })
}

function resolveStorage(name: (typeof STORAGE_GLOBALS)[number]): Storage {
  const jsdomWindow = (globalThis as unknown as JsdomHost).jsdom?.window
  return jsdomWindow?.[name] ?? createMemoryStorage()
}

function installStorageGlobal(name: (typeof STORAGE_GLOBALS)[number], storage: Storage): void {
  const targets: object[] = [globalThis]
  if (typeof window !== 'undefined' && window !== globalThis) {
    targets.push(window)
  }
  for (const target of targets) {
    try {
      Object.defineProperty(target, name, {
        value: storage,
        configurable: true,
        enumerable: true,
        writable: true,
      })
    } catch {
      try {
        (target as Record<string, unknown>)[name] = storage
      } catch {}
    }
  }
}

for (const name of STORAGE_GLOBALS) {
  installStorageGlobal(name, resolveStorage(name))
}
