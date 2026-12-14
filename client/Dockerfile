# The web UI image: the Vite build served by unprivileged nginx on port 8080.
# Build from this directory:
#   docker build -t stremio-ncore-addon-client client
# The Go server proxies to it (CLIENT_URL); see ../compose.yaml.

# The build output is static files, so it runs once on the build host.
FROM --platform=$BUILDPLATFORM node:26-trixie-slim AS build
WORKDIR /app

# The packageManager version from package.json.
RUN npm install -g pnpm@11.5.1

# .pnpmfile.cjs is recorded in pnpm-lock.yaml, so the frozen install needs it.
COPY package.json pnpm-lock.yaml .npmrc pnpm-workspace.yaml .pnpmfile.cjs ./
# Skip package install scripts: the build does not need them.
RUN pnpm install --frozen-lockfile --ignore-scripts

COPY tsconfig.json tsconfig.app.json tsconfig.test.json vite.config.ts ./
COPY src ./src
COPY public ./public
RUN pnpm build

FROM nginxinc/nginx-unprivileged:1.30.6-alpine
COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY --from=build /app/dist /usr/share/nginx/html

EXPOSE 8080
