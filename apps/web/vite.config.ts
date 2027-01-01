export default {
  server: {
    proxy: {
      '/api': 'http://localhost:3000',
      '/demo/health': 'http://127.0.0.1:8090',
      '/demo/run': 'http://127.0.0.1:8090',
    },
  },
};
