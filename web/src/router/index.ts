import { createRouter, createWebHistory, type RouteRecordRaw, type RouterHistory } from 'vue-router'
import KnowledgeGraphView from '../views/KnowledgeGraphView.vue'
import WikiWorkspaceView from '../views/WikiWorkspaceView.vue'
import ReviewInboxView from '../views/ReviewInboxView.vue'
import SpaceExplorerView from '../views/SpaceExplorerView.vue'

export const routes: RouteRecordRaw[] = [
  {
    path: '/',
    redirect: '/wiki',
  },
  {
    path: '/wiki/pending/:pendingId',
    name: 'wiki-pending',
    component: WikiWorkspaceView,
    meta: {
      title: '待审词条全文',
      description: '在完整词条百科工作区审阅待审变更全文与评论线程。',
      shape: 'entity',
    },
  },
  {
    path: '/wiki/:entityId?',
    name: 'wiki',
    component: WikiWorkspaceView,
    meta: {
      title: '词条百科',
      description: '浏览词条、实体及其来源证据的网络。',
      shape: 'entity',
    },
  },
  {
    path: '/objects/:entityId',
    name: 'object',
    component: WikiWorkspaceView,
    meta: {
      title: '词条百科',
      description: '浏览词条、实体及其来源证据的网络。',
      shape: 'entity',
    },
  },
  {
    path: '/inbox',
    name: 'inbox',
    component: ReviewInboxView,
    props: (route) => ({
      spacePath: typeof route.query.space === 'string' ? route.query.space : undefined,
      entityId: typeof route.query.entity_id === 'string' ? route.query.entity_id : undefined,
      initialTab: typeof route.query.tab === 'string' ? route.query.tab : undefined,
    }),
    meta: {
      title: '审查与待办',
      description: '处理待审修订、冲突与治理待办。',
      shape: 'case',
    },
  },
  {
    path: '/graph/:entityId?',
    name: 'graph',
    component: KnowledgeGraphView,
    meta: {
      title: '关联图谱',
      description: '探索实体关系与跨目录引用。',
      shape: 'agent',
    },
  },
  {
    path: '/spaces',
    name: 'spaces',
    component: SpaceExplorerView,
    meta: {
      title: '目录管理',
      description: '管理空间树、权限与协作配置。',
      shape: 'package',
    },
  },
  {
    path: '/:pathMatch(.*)*',
    redirect: '/wiki',
  },
]

export function createEryaRouter(history: RouterHistory = createWebHistory()) {
  return createRouter({
    history,
    routes,
  })
}
