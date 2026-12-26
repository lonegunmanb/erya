import { createApp } from 'vue'
import App from './App.vue'
import {
  hydrateBrowserSession,
  initSessionSync,
  refreshBrowserSessionCookie,
} from './api/session'
import { createEryaRouter } from './router'
import './styles/tokens.css'
import './styles/base.css'

if (hydrateBrowserSession()) {
  void refreshBrowserSessionCookie()
}
initSessionSync()

createApp(App).use(createEryaRouter()).mount('#app')
