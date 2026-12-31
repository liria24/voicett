<script setup lang="ts">
definePageMeta({
    auth: "user",
    middleware: () => navigateTo("/admin", { replace: true }),
});

onMounted(() => {
    void navigateTo("/admin", { replace: true });
});
</script>

<template>
    <div />
</template>
