import { mkdirSync, writeFileSync } from 'node:fs';
import { fileURLToPath, URL } from 'node:url';
import vue from '@vitejs/plugin-vue';
import { defineConfig, type Plugin } from 'vite';

// 开发模式下把后端接口代理到本机 Go 服务（默认 11435，可用 SCHNAPPI_BACKEND 覆盖）
const backend = process.env.SCHNAPPI_BACKEND || 'http://127.0.0.1:11435';

/**
 * 构建产物会编进 Go 程序（web/embed.go 的 go:embed all:dist），而 go:embed 要求 dist 里至少有一个文件。
 * 仓库里为此留了 web/dist/.gitkeep，但 vite 每次构建都会清空 dist，所以构建完把它补回来；
 * 否则构建之后 git 里会多出一条「删除 .gitkeep」，提交上去会让没构建过前端的人编译失败。
 */
function keepEmbedPlaceholder(): Plugin {
  return {
    name: 'schnappi:keep-embed-placeholder',
    apply: 'build',
    closeBundle() {
      const distDir = fileURLToPath(new URL('./dist', import.meta.url));
      mkdirSync(distDir, { recursive: true });
      writeFileSync(`${distDir}/.gitkeep`, '');
    },
  };
}

export default defineConfig({
  plugins: [vue(), keepEmbedPlaceholder()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': { target: backend, changeOrigin: false },
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
  },
});
