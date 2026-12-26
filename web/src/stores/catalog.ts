import { reactive, watch } from 'vue'
import { sessionState } from '../api/session'
import type { CatalogResp } from '../api/wiki'

export const sharedCatalogState = reactive<{
  catalog: CatalogResp | null
}>({
  catalog: null,
})

export function setSharedCatalog(resp: CatalogResp | null): void {
  sharedCatalogState.catalog = resp
}

watch(
  () => sessionState.generation,
  () => {
    sharedCatalogState.catalog = null
  },
)
