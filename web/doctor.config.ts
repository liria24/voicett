import { defineDoctorConfig } from "vite-doctor/config";
import vitehub from "vite-hub/doctor";

export default defineDoctorConfig({
    extensions: [vitehub],
});
