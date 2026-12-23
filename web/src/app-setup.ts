import "./assets/main.css";
import ui from "@nuxt/ui/vue-plugin";
import type { App } from "vue";

export default function setupApp(app: App): void {
    app.use(ui);
}
