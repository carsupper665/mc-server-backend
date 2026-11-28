<script setup>
import { RouterLink } from 'vue-router';
import { NButton, NSpace, NText } from 'naive-ui';
</script>

<template>
  <n-space vertical :size="20" role="status">
    <n-text>沒有權限查看此頁面</n-text>
    <RouterLink to="/">
      <n-button>返回 Dashboard</n-button>
    </RouterLink>
  </n-space>
</template>
