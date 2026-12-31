<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ApiError } from '../api/client'
import {
  clearBrowserSession,
  establishBrowserSession,
  sessionErrorMessage,
  sessionState,
} from '../api/session'
import type { OverlayMeta } from '../api/overlay'
import type { PrincipalKind } from '../api/types'
import type { TelemetryStatus } from '../api/ws'
import {
  clearActiveOverlay,
  isActiveOverlayStatus,
  openCreateOverlayModal,
  overlayState,
  overlayStatusBadgeClass,
  overlayStatusLabel,
  resolveOverlaySpacePath,
  routeOverlayId,
  setActiveOverlay,
} from '../stores/overlay'
import {
  canGoBack,
  canGoForward,
  navigateBack,
  navigateForward,
} from '../stores/workspace'
import ShapeIcon from './ShapeIcon.vue'

const props = withDefaults(
  defineProps<{ wsStatus?: TelemetryStatus; delegationOpen?: boolean }>(),
  {
    wsStatus: 'idle',
    delegationOpen: false,
  },
)

const emit = defineEmits<{
  (e: 'open-search'): void
  (e: 'toggle-telemetry'): void
  (e: 'open-create'): void
  (e: 'toggle-delegation'): void
  (e: 'open-overlay-dropdown'): void
}>()

const route = useRoute()
const router = useRouter()
const isKnowledgeBaseActive = computed(() => {
  const name = String(route.name ?? '')
  return name === 'wiki' || name === 'object' || name === 'wiki-pending' || name === 'spaces'
})

const overlayDropdownOpen = ref(false)
const overlayDropdownRef = ref<HTMLElement | null>(null)

const activeOverlays = computed(() =>
  overlayState.spaceOverlays.filter((item) => isActiveOverlayStatus(item.status)),
)

const currentSpacePath = computed(() => {
  const querySpace = typeof route.query.space === 'string' ? route.query.space.trim() : ''
  return resolveOverlaySpacePath(querySpace)
})

const currentRev = computed(() => overlayState.activeOverlay?.current_rev ?? 1)

const overlaySwitcherLabel = computed(() => {
  if (overlayState.activeOverlay) {
    return `◫ 描图纸: ${overlayState.activeOverlay.title} ▾`
  }
  return `◫ 主底图 (${activeOverlays.value.length}) ▾`
})

const overlaySwitcherStyle = computed(() => ({
  maxWidth: '196px',
  overflow: 'hidden',
  textOverflow: 'ellipsis',
  whiteSpace: 'nowrap',
  ...(overlayState.activeOverlay
    ? {
        borderColor: '#4D7396',
        background: 'rgba(77, 115, 150, 0.15)',
        color: '#8DB4D6',
        fontWeight: '700',
      }
    : {}),
}))

const overlayLinkId = computed(() => overlayState.activeOverlayId ?? routeOverlayId(route.query))

const knowledgeBaseTarget = computed(() => ({
  path: '/spaces',
  query: overlayLinkId.value ? { overlay: overlayLinkId.value } : {},
}))

const graphTarget = computed(() => ({
  path: '/graph',
  query: overlayLinkId.value ? { overlay: overlayLinkId.value } : {},
}))

function closeOverlayDropdown(): void {
  overlayDropdownOpen.value = false
}

function toggleOverlayDropdown(): void {
  const next = !overlayDropdownOpen.value
  if (next) {
    sessionPanelOpen.value = false
    emit('open-overlay-dropdown')
  }
  overlayDropdownOpen.value = next
}

function selectProductionView(): void {
  overlayDropdownOpen.value = false
  clearActiveOverlay()
  const nextQuery: Record<string, string> = {}
  for (const [key, value] of Object.entries(route.query)) {
    if (key === 'overlay') continue
    if (typeof value === 'string') {
      nextQuery[key] = value
    }
  }
  if (!nextQuery.space && currentSpacePath.value && currentSpacePath.value !== '/') {
    nextQuery.space = currentSpacePath.value
  }
  void router.replace({ path: route.path, query: nextQuery })
}

function selectOverlay(overlay: OverlayMeta): void {
  overlayDropdownOpen.value = false
  setActiveOverlay(overlay)
  void router.push({
    path: '/graph',
    query: { space: overlay.space_path, overlay: overlay.overlay_id },
  })
}

function handleCreateOverlay(): void {
  overlayDropdownOpen.value = false
  openCreateOverlayModal(currentSpacePath.value)
}

function handleDocumentPointer(event: Event): void {
  if (!overlayDropdownOpen.value) return
  const target = event.target as Node | null
  if (target && overlayDropdownRef.value?.contains(target)) return
  overlayDropdownOpen.value = false
}

function handleOverlayEscape(event: KeyboardEvent): void {
  if (event.key === 'Escape' && overlayDropdownOpen.value) {
    overlayDropdownOpen.value = false
  }
}

watch(() => props.delegationOpen, (open) => {
  if (open) overlayDropdownOpen.value = false
})

watch(() => route.fullPath, () => {
  overlayDropdownOpen.value = false
})

onMounted(() => {
  document.addEventListener('mousedown', handleDocumentPointer)
  document.addEventListener('click', handleDocumentPointer)
  window.addEventListener('keydown', handleOverlayEscape)
})

onBeforeUnmount(() => {
  document.removeEventListener('mousedown', handleDocumentPointer)
  document.removeEventListener('click', handleDocumentPointer)
  window.removeEventListener('keydown', handleOverlayEscape)
})

function handleGoBack(): void {
  navigateBack(router)
}

function handleGoForward(): void {
  navigateForward(router)
}

const sessionPanelOpen = ref(false)
const loginError = ref('')
const principalKind = ref<PrincipalKind>('USER')
const identityId = ref('')
const token = ref('')

const statusLabel = computed(() => {
  switch (props.wsStatus) {
    case 'connected':
      return '实时 · 已连接'
    case 'connecting':
      return '实时 · 连接中'
    case 'reconnecting':
      return '实时 · 重连中'
    case 'disconnected':
      return '实时 · 已断开'
    default:
      return '实时 · 未连接'
  }
})

function principalKindLabel(kind: string): string {
  switch (kind) {
    case 'USER':
      return '人类用户'
    case 'AGENT':
      return '智能体'
    case 'SERVICE':
      return '服务身份'
    default:
      return kind || '身份'
  }
}

const identityLabel = computed(() => {
  if (sessionState.authenticated) {
    return `${principalKindLabel(sessionState.principalKind)} · ${sessionState.identityId}`
  }
  if (sessionState.signOutUnconfirmed) {
    return `退出未确认 · ${sessionState.identityId || '只读会话'}`
  }
  if (sessionState.suspended) {
    return `会话待确认 · ${sessionState.identityId || '只读会话'}`
  }
  return '未登录只读会话'
})

function toggleSessionPanel(): void {
  sessionPanelOpen.value = !sessionPanelOpen.value
  if (sessionPanelOpen.value) {
    overlayDropdownOpen.value = false
  }
  loginError.value = ''
  if (!sessionPanelOpen.value) {
    token.value = ''
  }
}

async function submitLogin(): Promise<void> {
  loginError.value = ''
  try {
    await establishBrowserSession({
      token: token.value,
      principalKind: principalKind.value,
      identityId: identityId.value,
    })
    token.value = ''
    sessionPanelOpen.value = false
  } catch (error) {
    const fallback = sessionErrorMessage(error)
    loginError.value =
      error instanceof ApiError && error.code === 'INVALID_CREDENTIALS'
        ? fallback
        : sessionState.error || fallback
  } finally {
    token.value = ''
  }
}

async function submitLogout(): Promise<void> {
  loginError.value = ''
  try {
    await clearBrowserSession()
    sessionPanelOpen.value = false
  } catch (error) {
    loginError.value = sessionErrorMessage(error, 'logout')
  }
}
</script>

<template>
  <header class="hud-shell" @keydown.esc="closeOverlayDropdown">
    <RouterLink to="/wiki" class="hud-brand" aria-label="ERYA 尔雅首页">
      <span class="hud-brand__mark" aria-hidden="true">▲</span>
      <span class="hud-brand__text">ERYA // 尔雅</span>
    </RouterLink>

    <div class="hud-history" role="group" aria-label="页面历史导航">
      <button
        type="button"
        class="hud-history__btn"
        data-testid="hud-nav-back"
        title="上一页"
        aria-label="上一页"
        :disabled="!canGoBack"
        @click="handleGoBack"
      >
        ←
      </button>
      <button
        type="button"
        class="hud-history__btn"
        data-testid="hud-nav-forward"
        title="下一页"
        aria-label="下一页"
        :disabled="!canGoForward"
        @click="handleGoForward"
      >
        →
      </button>
    </div>

    <button
      type="button"
      class="hud-search"
      aria-label="打开全局检索（⌘K）"
      @click="emit('open-search')"
    >
      <ShapeIcon shape="case" :size="12" />
      <span>检索</span>
      <kbd>⌘K</kbd>
    </button>

    <nav class="hud-nav" aria-label="工作区导航">
      <RouterLink
        :to="knowledgeBaseTarget"
        class="hud-nav__tab"
        :class="{ 'router-link-active': isKnowledgeBaseActive }"
      >
        知识库
      </RouterLink>
      <RouterLink :to="graphTarget" class="hud-nav__tab">关联图谱</RouterLink>
      <RouterLink to="/inbox" class="hud-nav__tab">审查与待办</RouterLink>
    </nav>

    <div class="hud-right">
      <div ref="overlayDropdownRef" class="ov-dropdown-wrap">
        <button
          type="button"
          class="hud-action hud-overlay-switcher"
          :class="{ 'is-overlay-active': Boolean(overlayState.activeOverlay) }"
          data-testid="overlay-switcher"
          :aria-expanded="overlayDropdownOpen"
          aria-haspopup="menu"
          :style="overlaySwitcherStyle"
          @click="toggleOverlayDropdown"
        >
          {{ overlaySwitcherLabel }}
        </button>

        <div
          v-if="overlayDropdownOpen"
          class="ov-dropdown"
          data-testid="overlay-dropdown"
          role="menu"
          aria-label="描图纸视图层切换"
        >
          <div class="ov-dd-head">
            <span>视图层切换 · {{ currentSpacePath }}</span>
            <span class="badge b-ice tabular">rev {{ currentRev }}</span>
          </div>
          <button
            type="button"
            class="ov-dd-item"
            :class="{ active: !overlayState.activeOverlay }"
            data-testid="overlay-production-row"
            role="menuitem"
            @click="selectProductionView"
          >
            <span class="ov-dd-item__row">
              <strong class="ov-dd-item__title">✓ 主底图 (Production)</strong>
              <span v-if="!overlayState.activeOverlay" class="badge b-sage">当前视图</span>
            </span>
            <span class="ov-dd-item__meta">rev {{ currentRev }} · 底图视图</span>
          </button>
          <button
            v-for="item in activeOverlays"
            :key="item.overlay_id"
            type="button"
            class="ov-dd-item"
            :class="{ active: overlayState.activeOverlayId === item.overlay_id }"
            :data-testid="`overlay-row-${item.overlay_id}`"
            role="menuitem"
            @click="selectOverlay(item)"
          >
            <span class="ov-dd-item__row">
              <strong class="ov-dd-item__title">◫ {{ item.title }}</strong>
              <span class="badge" :class="overlayStatusBadgeClass(item.status)">
                {{ overlayStatusLabel(item.status) }} v{{ item.current_rev ?? 1 }}
              </span>
            </span>
            <span class="ov-dd-item__meta">目录 {{ item.space_path }} · rev {{ item.current_rev ?? 1 }}</span>
          </button>
          <div v-if="activeOverlays.length === 0" class="ov-dd-empty">当前目录暂无进行中的描图纸</div>
          <div class="ov-dd-foot">
            <button type="button" class="btn-sm btn-sage-solid" data-testid="overlay-new" @click="handleCreateOverlay">
              + 新建描图纸...
            </button>
            <button type="button" class="btn-sm" data-testid="overlay-close" @click="closeOverlayDropdown">
              关闭
            </button>
          </div>
        </div>
      </div>

      <button
        type="button"
        class="hud-action hud-action--create"
        data-testid="hud-create-object-btn"
        @click="emit('open-create')"
      >
        + 新建词条
      </button>

      <button
        type="button"
        class="hud-action"
        :class="{ 'is-active': delegationOpen }"
        :aria-expanded="delegationOpen"
        data-testid="hud-delegation-btn"
        @click="emit('toggle-delegation')"
      >
        🔑 委托凭据
      </button>

      <button
        type="button"
        class="hud-status"
        :class="`is-${wsStatus}`"
        :aria-label="`实时遥测：${statusLabel}`"
        @click="emit('toggle-telemetry')"
      >
        <span class="hud-status__dot" aria-hidden="true"></span>
        <span>{{ statusLabel }}</span>
      </button>

      <div class="hud-identity">
        <button
          type="button"
          class="hud-identity__trigger"
          :aria-expanded="sessionPanelOpen"
          aria-haspopup="dialog"
          @click="toggleSessionPanel"
        >
          <ShapeIcon
            :shape="
              sessionState.authenticated ||
              sessionState.signOutUnconfirmed ||
              sessionState.suspended
                ? 'user'
                : 'case'
            "
            :size="12"
          />
          <span class="hud-identity__label">{{ identityLabel }}</span>
        </button>

        <form
          v-if="sessionPanelOpen"
          class="hud-identity__panel erya-reticle"
          role="dialog"
          aria-label="只读浏览器会话"
          @submit.prevent="submitLogin"
        >
          <div class="hud-identity__header">
            <span class="hud-identity__title">只读浏览器会话</span>
            <span class="hud-identity__hint">
              {{
                sessionState.authenticated
                  ? '已建立'
                  : sessionState.signOutUnconfirmed
                    ? '退出未确认'
                    : sessionState.suspended
                      ? '会话待确认'
                      : '未建立'
              }}
            </span>
          </div>
          <p class="hud-identity__copy">
            凭据仅用于换取同源 HttpOnly 只读会话 Cookie，保存在内存中，不会出现在地址栏或链接中。
          </p>
          <label class="hud-field">
            <span class="hud-field__label">主体类型</span>
            <select v-model="principalKind" class="hud-field__input" aria-label="主体类型">
              <option value="USER">人类用户</option>
              <option value="AGENT">智能体</option>
            </select>
          </label>
          <label class="hud-field">
            <span class="hud-field__label">主体标识</span>
            <input
              v-model="identityId"
              class="hud-field__input"
              type="text"
              placeholder="例如 user:admin"
              autocomplete="off"
              spellcheck="false"
              aria-label="主体标识"
            />
          </label>
          <label class="hud-field">
            <span class="hud-field__label">访问令牌</span>
            <input
              v-model="token"
              class="hud-field__input"
              type="password"
              placeholder="输入访问令牌"
              autocomplete="off"
              aria-label="访问令牌"
            />
          </label>
          <p v-if="loginError" class="hud-identity__error" role="alert">{{ loginError }}</p>
          <div class="hud-identity__actions">
            <button type="submit" class="hud-btn hud-btn--primary" :disabled="sessionState.pending">
              {{ sessionState.pending ? '处理中…' : '建立只读会话' }}
            </button>
            <button
              v-if="sessionState.authenticated || sessionState.signOutUnconfirmed"
              type="button"
              class="hud-btn"
              :disabled="sessionState.pending"
              @click="submitLogout"
            >
              {{ sessionState.signOutUnconfirmed ? '重试退出会话' : '退出会话' }}
            </button>
          </div>
          <p
            v-if="(sessionState.authenticated || sessionState.signOutUnconfirmed) && sessionState.expiresAt"
            class="hud-identity__expiry tabular"
          >
            到期：{{ sessionState.expiresAt }}
          </p>
        </form>
      </div>
    </div>
  </header>
</template>

<style scoped>
.hud-shell {
  position: relative;
  z-index: 30;
  display: flex;
  align-items: center;
  gap: 14px;
  height: var(--erya-hud-height);
  flex: 0 0 var(--erya-hud-height);
  padding: 0 16px;
  background: var(--erya-bg-surface);
  border-bottom: 1px solid var(--erya-border-subtle);
}

.hud-brand {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
  color: var(--erya-text-primary);
  font-family: var(--erya-font-display);
  font-size: 16px;
  font-weight: 700;
  letter-spacing: 0.05em;
  line-height: 1;
  text-decoration: none;
  white-space: nowrap;
}

.hud-brand__mark {
  color: var(--erya-signal-crimson);
  font-size: 14px;
  animation: erya-samaritan-pulse 3s ease-in-out infinite;
}

.hud-history {
  display: inline-flex;
  align-items: center;
  gap: 2px;
}

.hud-history__btn {
  width: 26px;
  height: 26px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 13px;
  line-height: 1;
  cursor: pointer;
}

.hud-history__btn:hover:not(:disabled) {
  border-color: var(--erya-signal-ice);
  color: var(--erya-sig-ice-hi);
}

.hud-history__btn:disabled {
  opacity: 0.35;
  cursor: not-allowed;
}

.hud-search {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 156px;
  height: 28px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 12px;
  font-weight: 500;
  letter-spacing: 0.02em;
}

.hud-search:hover,
.hud-search:focus-visible {
  border-color: var(--erya-signal-ice);
  color: var(--erya-text-primary);
}

.hud-search kbd {
  margin-left: auto;
  padding: 0 4px;
  border: 1px solid var(--erya-border-subtle);
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 600;
  line-height: 16px;
}

.hud-nav {
  display: flex;
  align-self: stretch;
  align-items: stretch;
  gap: 2px;
  min-width: 0;
}

.hud-nav__tab {
  display: flex;
  align-items: center;
  padding: 0 14px;
  border-top: 2px solid transparent;
  border-bottom: 2px solid transparent;
  color: var(--erya-text-secondary);
  font-size: 13px;
  font-weight: 500;
  text-decoration: none;
  white-space: nowrap;
}

.hud-nav__tab:hover {
  color: var(--erya-text-primary);
  background: rgba(77, 115, 150, 0.06);
}

.hud-nav__tab.router-link-active {
  border-bottom-color: var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-text-primary);
}

.hud-right {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-left: auto;
  min-width: 0;
}

.hud-action {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 28px;
  padding: 0 9px;
  border: 1px solid var(--erya-border-strong);
  background: var(--erya-bg-elevated);
  color: var(--erya-text-primary);
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}

.hud-action:hover,
.hud-action.is-active {
  border-color: var(--erya-signal-ice);
  color: var(--erya-sig-ice-hi);
}

.hud-action--create {
  border-color: var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-sig-ice-hi);
}

.hud-action--create:hover {
  border-color: var(--erya-sig-ice-hi);
  background: rgba(77, 115, 150, 0.2);
}

.ov-dropdown-wrap {
  position: relative;
  min-width: 0;
}

.hud-overlay-switcher {
  max-width: 196px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.hud-overlay-switcher.is-overlay-active {
  border-color: #4D7396;
  background: rgba(77, 115, 150, 0.15);
  color: #8DB4D6;
  font-weight: 700;
}

.ov-dropdown {
  position: absolute;
  top: 34px;
  right: 0;
  z-index: 70;
  display: flex;
  flex-direction: column;
  width: 320px;
  border-radius: 0;
  background: #1B2638;
  border: 1px solid #8DB4D6;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.55);
}

.ov-dd-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 11px;
  background: #151E2C;
  border-bottom: 1px solid #2F3F57;
  font-family: var(--erya-font-mono);
  font-size: 10.5px;
  color: var(--erya-text-secondary);
}

.ov-dd-item {
  display: flex;
  flex-direction: column;
  gap: 3px;
  width: 100%;
  padding: 9px 11px;
  text-align: left;
  background: transparent;
  border: none;
  border-bottom: 1px solid #222F42;
  border-left: 3px solid transparent;
  border-radius: 0;
  color: var(--erya-text-primary);
  cursor: pointer;
}

.ov-dd-item:hover {
  background: rgba(77, 115, 150, 0.14);
}

.ov-dd-item.active {
  border-left-color: #8DB4D6;
  background: rgba(77, 115, 150, 0.10);
}

.ov-dd-item__row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.ov-dd-item__title {
  font-size: 12px;
  color: #DCE5F0;
}

.ov-dd-item__meta {
  font-size: 11px;
  color: var(--erya-text-secondary);
}

.ov-dd-empty {
  padding: 12px 11px;
  font-size: 11.5px;
  color: var(--erya-text-muted);
}

.ov-dd-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 8px 11px;
  background: #121A26;
}

.badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 1px solid transparent;
  border-radius: 0;
  font-family: var(--erya-font-mono);
  font-size: 10px;
  font-weight: 700;
  line-height: 1.25;
  white-space: nowrap;
}

.b-ice {
  color: #8DB4D6;
  background: rgba(77, 115, 150, 0.16);
  border-color: #4D7396;
}

.b-sage {
  color: #7EC4A7;
  background: rgba(66, 117, 98, 0.18);
  border-color: #427562;
}

.b-amber {
  color: #DFB564;
  background: rgba(154, 120, 56, 0.16);
  border-color: #9A7838;
}

.b-slate {
  color: var(--erya-text-secondary);
  background: rgba(100, 116, 139, 0.16);
  border-color: #64748B;
}

.btn-sm {
  height: 24px;
  padding: 0 8px;
  display: inline-flex;
  align-items: center;
  gap: 5px;
  background: var(--erya-bg-elevated);
  border: 1px solid var(--erya-border-strong);
  border-radius: 0;
  color: var(--erya-text-primary);
  font-size: 11px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}

.btn-sm:hover {
  border-color: #8DB4D6;
}

.btn-sage-solid {
  background: #366453;
  border-color: #7EC4A7;
  color: #ECF6F2;
  font-weight: 700;
}

.btn-sage-solid:hover {
  background: #427562;
}

.hud-status,
.hud-identity__trigger {
  display: flex;
  align-items: center;
  gap: 6px;
  height: 28px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 12px;
  font-weight: 600;
  white-space: nowrap;
}

.hud-status:hover,
.hud-identity__trigger:hover {
  border-color: var(--erya-border-strong);
  color: var(--erya-text-primary);
}

.hud-status__dot {
  width: 6px;
  height: 6px;
  flex: 0 0 6px;
  background: var(--erya-neutral-slate);
}

.hud-status.is-connected .hud-status__dot {
  background: var(--erya-signal-sage);
  box-shadow: 0 0 6px rgba(66, 117, 98, 0.65);
}

.hud-status.is-connecting .hud-status__dot,
.hud-status.is-reconnecting .hud-status__dot {
  background: var(--erya-signal-amber);
  animation: erya-telemetry-tick 1.3s ease-in-out infinite;
}

.hud-status.is-disconnected .hud-status__dot {
  background: var(--erya-signal-crimson);
}

.hud-identity {
  position: relative;
}

.hud-identity__label {
  max-width: 164px;
  overflow: hidden;
  text-overflow: ellipsis;
}

.hud-identity__panel {
  position: absolute;
  top: 34px;
  right: 0;
  z-index: 50;
  display: grid;
  gap: 10px;
  width: 330px;
  padding: 14px;
  background-color: var(--erya-bg-elevated);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.35);
  animation: erya-panel-enter 140ms ease-out;
}

.hud-identity__header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.hud-identity__title {
  font-family: var(--erya-font-display);
  font-size: 15px;
  font-weight: 700;
  letter-spacing: 0.02em;
  color: var(--erya-text-primary);
}

.hud-identity__hint {
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 600;
  letter-spacing: 0.05em;
}

.hud-identity__copy {
  margin: 0;
  padding: 8px 10px;
  border-left: 2px solid var(--erya-signal-ice);
  background: var(--erya-signal-ice-tint);
  color: var(--erya-text-secondary);
  font-size: 12px;
  line-height: 1.5;
}

.hud-field {
  display: grid;
  gap: 4px;
}

.hud-field__label {
  color: var(--erya-text-muted);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.05em;
}

.hud-field__input {
  width: 100%;
  height: 30px;
  padding: 0 8px;
  border: 1px solid var(--erya-border-subtle);
  border-radius: 0;
  background: var(--erya-bg-inset);
  color: var(--erya-text-primary);
  font-family: var(--erya-font-mono);
  font-size: 12px;
  font-weight: 500;
  outline: none;
}

.hud-field__input:focus {
  border-color: var(--erya-signal-ice);
}

.hud-identity__error {
  margin: 0;
  padding: 8px 10px;
  border-left: 2px solid var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-text-primary);
  font-size: 12px;
}

.hud-identity__actions {
  display: flex;
  gap: 8px;
}

.hud-btn {
  height: 28px;
  padding: 0 10px;
  border: 1px solid var(--erya-border-subtle);
  background: var(--erya-bg-inset);
  color: var(--erya-text-secondary);
  font-size: 12px;
  font-weight: 600;
}

.hud-btn:hover:not(:disabled) {
  border-color: var(--erya-border-strong);
  color: var(--erya-text-primary);
}

.hud-btn--primary {
  border-color: var(--erya-signal-crimson);
  background: var(--erya-signal-crimson-tint);
  color: var(--erya-text-primary);
}

.hud-btn:disabled {
  opacity: 0.5;
  cursor: default;
}

.hud-identity__expiry {
  margin: 0;
  color: var(--erya-text-muted);
  font-family: var(--erya-font-mono);
  font-size: 11px;
  font-weight: 500;
}

@media (max-width: 980px) {
  .hud-nav__tab {
    padding: 0 8px;
    font-size: 12px;
  }

  .hud-status span:last-child {
    display: none;
  }

  .hud-identity__label {
    max-width: 100px;
  }
}
</style>
