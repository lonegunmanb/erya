import { createApp } from 'vue'
import App from './App.vue'
import { createEryaRouter } from './router'
import './styles/tokens.css'
import './styles/base.css'

createApp(App).use(createEryaRouter()).mount('#app')
