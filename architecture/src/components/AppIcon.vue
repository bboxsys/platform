<script setup lang="ts">
import { h } from 'vue'
import { iconNode, type IconName } from '@/lib/icons'

// An icon from the model's registry, drawn like a lucide component: it takes
// its size from the `size-*` class and its color from the text color.
const props = defineProps<{ name: IconName }>()

const Shapes = () => iconNode(props.name).map(([tag, attrs]) => h(tag, attrs))
</script>

<template>
  <svg
    xmlns="http://www.w3.org/2000/svg"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    stroke-width="1.75"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
    class="size-4 shrink-0"
  >
    <Shapes />
  </svg>
</template>
