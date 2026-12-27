# Builds the addon image (server + web UI): `docker buildx bake` (add --push to publish).
# TAG selects the image tag, e.g. TAG=1.0.0 docker buildx bake --push.
variable "TAG" {
  default = "latest"
}

group "default" {
  targets = ["server"]
}

target "server" {
  context    = "."
  dockerfile = "server/Dockerfile"
  platforms  = ["linux/amd64", "linux/arm64"]
  tags       = ["detarkende/stremio-ncore-addon:${TAG}"]
}
