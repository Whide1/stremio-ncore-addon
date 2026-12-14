FROM node:26-trixie-slim AS base
WORKDIR /app

COPY package.json pnpm-lock.yaml .npmrc pnpm-workspace.yaml .pnpmfile.cjs ./
COPY ./patches ./patches

RUN npm install -g pnpm

FROM base AS build

# Install build dependencies
RUN apt-get update && apt-get install -y --no-install-recommends \
    python3 make g++ \
    && rm -rf /var/lib/apt/lists/*

RUN pnpm install --frozen-lockfile

COPY . .
RUN pnpm build

RUN pnpm prune --prod

FROM gcr.io/distroless/nodejs26-debian13 AS production
WORKDIR /app

COPY --from=build /app/dist .
COPY --from=build /app/node_modules ./node_modules

ENV NODE_ENV="production"
ENV ADDON_DIR="/addon"
EXPOSE 3000 3443 6881

# The distroless nodejs image already uses node as its entrypoint
CMD ["--enable-source-maps", "./server.js"]
