# Builds both images: `docker buildx bake` (add --push to publish).
# TAG selects the image tag, e.g. TAG=1.0.0 docker buildx bake --push.
variable "TAG" {
  default = "latest"
}

group "default" {
  targets = ["server", "client"]
}

target "server" {
  context   = "server"
  platforms = ["linux/amd64", "linux/arm64"]
  tags      = ["detarkende/stremio-ncore-addon:${TAG}"]
}

target "client" {
  context   = "client"
  platforms = ["linux/amd64", "linux/arm64"]
  tags      = ["detarkende/stremio-ncore-addon-client:${TAG}"]
}
