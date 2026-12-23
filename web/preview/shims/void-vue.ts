import { defineComponent, h } from "vue";

export const Link = defineComponent({
    name: "PreviewLink",
    props: {
        href: {
            type: String,
            required: true,
        },
    },
    setup(props, { slots, attrs }) {
        return () => h("a", { ...attrs, href: props.href }, slots.default?.());
    },
});
