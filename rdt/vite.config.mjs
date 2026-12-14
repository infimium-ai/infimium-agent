import { defineConfig } from 'vite';
import react from '@vitejs/plugin-react';
import { fileURLToPath } from 'node:url';
export default defineConfig({ root: fileURLToPath(new URL('./ui', import.meta.url)), plugins: [react()], resolve: { dedupe: ['react', 'react-dom'] }, build: { outDir: '../dist', emptyOutDir: true, sourcemap: false } });
