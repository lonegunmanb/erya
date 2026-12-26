import { createApp } from 'vue'
import App from './App.vue'
import { hydrateBrowserSession, initSessionSync } from './api/session'
import { createEryaRouter } from './router'
import './styles/tokens.css'
import './styles/base.css'

hydrateBrowserSession()
initSessionSync()

createApp(App).use(createEryaRouter()).mount('#app')
