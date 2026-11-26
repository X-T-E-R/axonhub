import path from 'path';
import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react-swc';
// import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite';
import tanstackRouter from '@tanstack/router-plugin/vite';

// https://vite.dev/config/
const proxyConfig = {
  '/install.sh': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
  '/api': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
  '/portal/oidc': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
  '/portal/graphql': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
  '/portal/feedback': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
  '/admin': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
  '/oauth': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
    bypass: (req: { url?: string }) => {
      if (req.url?.includes('idp-callback')) {
        return req.url;
      }
    },
  },
  '/v1': {
    target: process.env.VITE_API_URL || 'http://localhost:8090',
    changeOrigin: true,
  },
};

export default defineConfig({
  plugins: [
    tanstackRouter({
      target: 'react',
      autoCodeSplitting: true,
    }),
    react(),
    tailwindcss(),
  ],
  resolve: {
    alias: {
      '@': path.resolve(__dirname, './src'),
      '@tabler/icons-react': '@tabler/icons-react/dist/esm/icons/index.mjs',
    },
  },
  server: {
    port: process.env.VITE_PORT ? parseInt(process.env.VITE_PORT) : 5173,
    proxy: proxyConfig,
  },
  preview: {
    port: process.env.VITE_PORT ? parseInt(process.env.VITE_PORT) : 4173,
    proxy: proxyConfig,
  },
});
