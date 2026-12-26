import { reactive, watch } from 'vue'
import { EryaApiClient } from '../api/client'
import { activeCredentials, sessionState } from '../api/session'
import type { CatalogResp } from '../api/wiki'
import { onEryaBroadcast, type EryaBroadcast } from './telemetry'

export const sharedCatalogState = reactive<{
  catalog: CatalogResp | null
  loading: boolean
}>({
  catalog: null,
  loading: false,
})

const defaultClient = new EryaApiClient({
  getCredentials: () => activeCredentials(),
})

let refreshTimer: ReturnType<typeof setTimeout> | null = null
let inFlightEpoch = 0

export function setSharedCatalog(resp: CatalogResp | null): void {
  sharedCatalogState.catalog = resp
}

export async function refreshSharedCatalog(
  fetcher?: () => Promise<CatalogResp>,
): Promise<CatalogResp | null> {
  if (!sessionState.authenticated && !fetcher) {
    return null
  }
  const epoch = ++inFlightEpoch
  const startGen = sessionState.generation
  sharedCatalogState.loading = true
  try {
    const resp = fetcher
      ? await fetcher()
      : await defaultClient.request<CatalogResp>('GET', '/api/v1/catalog')
    if (epoch !== inFlightEpoch || sessionState.generation !== startGen) {
      return null
    }
    if (resp) {
      sharedCatalogState.catalog = resp
    }
    return resp ?? null
  } catch {
    return null
  } finally {
    if (epoch === inFlightEpoch) {
      sharedCatalogState.loading = false
    }
  }
}

function isCatalogAffectingBroadcast(message: EryaBroadcast): boolean {
  const rawType = (message.record?.event?.type ?? '').toLowerCase()
  if (!rawType) return false
  return (
    rawType.includes('space') ||
    rawType.includes('entity') ||
    rawType.includes('object') ||
    rawType.includes('catalog') ||
    rawType.includes('archive') ||
    rawType.includes('restore') ||
    rawType.includes('revision.committed') ||
    rawType.includes('move')
  )
}

onEryaBroadcast((message) => {
  if (!sessionState.authenticated || !isCatalogAffectingBroadcast(message)) {
    return
  }
  if (refreshTimer !== null) {
    clearTimeout(refreshTimer)
  }
  refreshTimer = setTimeout(() => {
    refreshTimer = null
    if (sessionState.authenticated) {
      void refreshSharedCatalog()
    }
  }, 200)
})

watch(
  () => sessionState.generation,
  () => {
    inFlightEpoch += 1
    if (refreshTimer !== null) {
      clearTimeout(refreshTimer)
      refreshTimer = null
    }
    sharedCatalogState.catalog = null
    sharedCatalogState.loading = false
  },
)
