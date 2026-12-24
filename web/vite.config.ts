import { defineConfig } from 'vite'

// 插件只能注册精确的 GET 资源路径。文件名固定，由服务端统一禁止缓存。
export default defineConfig({
  base: './',
  build: {
    outDir: '../internal/admin/memberweb',
    emptyOutDir: true,
    modulePreload: false,
    cssCodeSplit: false,
    rolldownOptions: {
      output: {
        entryFileNames: 'connect.js',
        assetFileNames: 'connect.[ext]',
      },
    },
  },
})
