FROM node:22-bookworm-slim
WORKDIR /app
COPY package*.json ./
RUN npm ci --omit=dev --no-audit --no-fund
COPY server.mjs roles.mjs ./
USER node
ENV NODE_ENV=production
EXPOSE 3001
CMD ["node", "server.mjs"]
