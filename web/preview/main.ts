import "../src/assets/main.css";
import ui from "@nuxt/ui/vue-plugin";
import { createApp } from "vue";
import PreviewApp from "./PreviewApp.vue";

const app = createApp(PreviewApp);
app.use(ui);
app.mount("#app");
