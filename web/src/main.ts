import { createApp } from 'vue'
import { createPinia } from 'pinia'
import App from './App.vue'
import router from './router'
import { dismissActionMenu } from './dismissActionMenu'
import { escapeDismiss } from './escapeDismiss'
import './style.css'

const app = createApp(App)
app.use(createPinia())
app.use(router)
app.directive('dismiss-action-menu', dismissActionMenu)
app.directive('escape-dismiss', escapeDismiss)
app.mount('#app')
