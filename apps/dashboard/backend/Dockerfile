# Sunucu kurulumu için (deploy/docker). better-sqlite3 native bir modül olduğu için build stage'de
# derleme araçları (python3/make/g++) gerekiyor - runtime stage'de bu araçlar
# purge edilip sadece derlenmiş .node dosyası kalıyor (imaj boyutu).

FROM node:22-bookworm-slim AS builder
WORKDIR /app
COPY package.json package-lock.json ./
RUN apt-get update && apt-get install -y --no-install-recommends python3 make g++ \
    && rm -rf /var/lib/apt/lists/*
RUN npm ci
COPY . .
RUN npm run build

FROM node:22-bookworm-slim AS runtime
WORKDIR /app
ENV NODE_ENV=production
ENV AMADEUS_BIND_HOST=0.0.0.0
COPY package.json package-lock.json ./
RUN apt-get update && apt-get install -y --no-install-recommends python3 make g++ \
    && rm -rf /var/lib/apt/lists/* \
    && npm ci --omit=dev \
    && apt-get purge -y python3 make g++ \
    && apt-get autoremove -y
COPY --from=builder /app/dist ./dist
COPY --from=builder /app/drizzle ./drizzle

# AMADEUS_DASHBOARD_DB_PATH (kalıcı volume) buraya işaret
# etmeli - resolveDbPath()'in varsayılanı (homedir()/.amadeus/dashboard/)
# konteynerde kalıcı değil.
RUN mkdir -p /data && chown node:node /data

EXPOSE 3100
CMD ["node", "dist/main"]
