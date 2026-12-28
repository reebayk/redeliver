# Build from the repo root: docker build -f apps/store/Dockerfile .
FROM node:24-alpine AS web
WORKDIR /web
COPY apps/web/package*.json ./
RUN npm ci
COPY apps/web ./
RUN npm run build

FROM node:24-alpine AS store
WORKDIR /store
COPY apps/store/package*.json ./
RUN npm ci
COPY apps/store ./
RUN npm run build && npm prune --omit=dev

FROM node:24-alpine
ENV NODE_ENV=production
WORKDIR /app/store
COPY --from=store /store/package.json ./
COPY --from=store /store/node_modules ./node_modules
COPY --from=store /store/dist ./dist
COPY --from=store /store/migrations ./migrations
COPY --from=web /web/dist ../web/dist
USER node
EXPOSE 3000
CMD ["node", "dist/server.js"]
