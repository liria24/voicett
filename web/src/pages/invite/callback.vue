<script setup lang="ts">
import type { InviteCallbackProps } from "../../types/dashboard";

const props = defineProps<InviteCallbackProps>();
</script>

<template>
    <div
        class="flex min-h-screen items-center justify-center bg-slate-50 px-4 py-12 dark:bg-slate-950"
    >
        <div class="w-full max-w-lg">
            <UCard>
                <div class="text-center">
                    <div
                        v-if="props.guildIconUrl && props.status === 'success'"
                        class="mx-auto mb-4 h-16 w-16 overflow-hidden rounded-2xl border border-slate-200 shadow-sm dark:border-slate-700"
                    >
                        <img
                            :src="props.guildIconUrl"
                            :alt="props.guildName ?? 'Discord サーバー'"
                            class="h-full w-full object-cover"
                        />
                    </div>
                    <div
                        v-else
                        class="mx-auto mb-4 flex h-14 w-14 items-center justify-center rounded-full"
                        :class="{
                            'bg-emerald-100 text-emerald-600 dark:bg-emerald-950/70 dark:text-emerald-400':
                                props.status === 'success',
                            'bg-sky-100 text-sky-600 dark:bg-sky-950/70 dark:text-sky-400':
                                props.status === 'cancelled',
                            'bg-rose-100 text-rose-600 dark:bg-rose-950/70 dark:text-rose-400':
                                props.status === 'error',
                        }"
                    >
                        <UIcon
                            :name="
                                props.status === 'success'
                                    ? 'i-lucide-check-circle-2'
                                    : props.status === 'cancelled'
                                      ? 'i-lucide-info'
                                      : 'i-lucide-alert-triangle'
                            "
                            class="h-7 w-7"
                        />
                    </div>

                    <h1 class="text-xl font-bold tracking-tight">{{ props.heading }}</h1>
                    <p class="mt-2 text-sm leading-relaxed text-slate-600 dark:text-slate-400">
                        {{ props.message }}
                    </p>
                </div>

                <div
                    v-if="props.status === 'success'"
                    class="mt-6 space-y-2.5 rounded-xl bg-slate-100/80 p-4 text-left text-sm dark:bg-slate-900"
                >
                    <p class="text-xs font-semibold uppercase tracking-wider text-slate-500 dark:text-slate-400">
                        はじめの 3 ステップ
                    </p>
                    <div class="flex items-start gap-2.5">
                        <UBadge color="primary" variant="subtle" size="xs">1</UBadge>
                        <p class="text-slate-700 dark:text-slate-300">
                            ボイスチャンネルに入って <code class="rounded bg-slate-200/80 px-1.5 py-0.5 text-xs dark:bg-slate-800">/join</code> を実行すると読み上げが始まります。
                        </p>
                    </div>
                    <div class="flex items-start gap-2.5">
                        <UBadge color="primary" variant="subtle" size="xs">2</UBadge>
                        <p class="text-slate-700 dark:text-slate-300">
                            自分の声や速度は <code class="rounded bg-slate-200/80 px-1.5 py-0.5 text-xs dark:bg-slate-800">/voice</code> からいつでも変更できます。
                        </p>
                    </div>
                    <div class="flex items-start gap-2.5">
                        <UBadge color="primary" variant="subtle" size="xs">3</UBadge>
                        <p class="text-slate-700 dark:text-slate-300">
                            サーバー全体の既定エンジンや音量・辞書は <code class="rounded bg-slate-200/80 px-1.5 py-0.5 text-xs dark:bg-slate-800">/settings</code>・<code class="rounded bg-slate-200/80 px-1.5 py-0.5 text-xs dark:bg-slate-800">/dict list</code> で管理できます。
                        </p>
                    </div>
                </div>

                <div class="mt-6 flex flex-col gap-2.5 sm:flex-row sm:justify-center">
                    <UButton
                        v-if="props.status === 'success' && props.discordServerUrl"
                        as="a"
                        :href="props.discordServerUrl"
                        target="_blank"
                        rel="noopener noreferrer"
                        color="primary"
                        size="lg"
                        icon="i-lucide-external-link"
                    >
                        Discord でサーバーを開く
                    </UButton>
                    <UButton
                        v-else
                        as="a"
                        href="/invite"
                        color="primary"
                        size="lg"
                        icon="i-lucide-rotate-cw"
                    >
                        もう一度招待する
                    </UButton>
                </div>
            </UCard>
        </div>
    </div>
</template>
