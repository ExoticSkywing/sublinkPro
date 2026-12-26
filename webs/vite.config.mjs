import { fileURLToPath } from 'node:url';
import { defineConfig, loadEnv } from 'vite';
import react from '@vitejs/plugin-react';
import jsconfigPaths from 'vite-jsconfig-paths';
import { VitePWA } from 'vite-plugin-pwa';

export default defineConfig(({ mode }) => {
  // depending on your application, base can also be "/"
  const env = loadEnv(mode, process.cwd(), '');
  const API_URL = `${env.VITE_APP_BASE_NAME}`;
  const PORT = 3000;
  const OPEN_BROWSER = env.VITE_OPEN_BROWSER !== 'false';

  return {
    server: {
      // Set VITE_OPEN_BROWSER=false for containerized development.
      open: OPEN_BROWSER,
      // this sets a default port to 3000
      port: PORT,
      host: true,
      // API proxy configuration
      proxy: {
        '/d/': {
          target: env.VITE_API_URL || 'http://localhost:8080',
          changeOrigin: false,
          secure: false
        },
        '/api': {
          target: env.VITE_API_URL || 'http://localhost:8080',
          changeOrigin: true,
          secure: false
        }
      }
    },
    build: {
      chunkSizeWarningLimit: 1600
    },
    preview: {
      open: true,
      host: true
    },
    define: {
      global: 'window'
    },
    resolve: {
      alias: {
        '@tabler/icons-react': '@tabler/icons-react/dist/esm/icons/index.mjs',
        '@monaco-editor/loader': fileURLToPath(new URL('./src/utils/monacoSetup.js', import.meta.url))
      }
    },
    base: API_URL,
    plugins: [
      react(),
      jsconfigPaths(),
      VitePWA({
        registerType: 'autoUpdate',
        includeAssets: ['images/favicon.ico', 'images/favicon.svg'],
        manifest: {
          name: 'ParaSpace',
          short_name: 'ParaSpace',
          description: '',
          theme_color: '#2296f3',
          background_color: '#ffffff',
          display: 'fullscreen',
          start_url: '/admin',
          icons: [
            {
              src: 'icon-192.png',
              sizes: '192x192',
              type: 'image/png'
            },
            {
              src: 'icon-512.png',
              sizes: '512x512',
              type: 'image/png'
            },
            {
              src: 'icon-512.png',
              sizes: '512x512',
              type: 'image/png',
              purpose: 'maskable'
            }
          ]
        },
        workbox: {
          // 依赖升级后主入口包可能略超 3 MiB，保持预缓存覆盖并避免 CI 构建失败。
          maximumFileSizeToCacheInBytes: 6 * 1024 * 1024,
          // 缓存静态资源（排除 html，因为后端会动态注入配置；排除懒加载的重型编辑器与地图 chunk）
          globPatterns: ['**/*.{js,css,ico,png,svg,woff2}'],
          globIgnores: [
            '**/*monaco*',
            '**/*editor.api*',
            '**/*NodeMap*',
            '**/*.worker*.js',
            '**/*ts.worker*',
            '**/dist-*.{js,css}',
            '**/*editor-*.css',
            '**/*codicon*'
          ],
          // 导航请求使用 NetworkFirst 策略
          // 这样每次都会尝试从服务器获取最新的 index.html（带配置注入）
          navigateFallback: null, // 禁用默认的导航回退
          runtimeCaching: [
            {
              // 导航请求使用 NetworkFirst 策略
              urlPattern: ({ request, url }) => request.mode === 'navigate' && !/^\/(api|c|d)(\/|$)/.test(url.pathname),
              handler: 'NetworkFirst',
              options: {
                cacheName: 'pages-cache',
                networkTimeoutSeconds: 3,
                expiration: {
                  maxEntries: 10,
                  maxAgeSeconds: 60 * 60 // 1小时
                }
              }
            }
          ]
        }
      })
    ]
  };
});
