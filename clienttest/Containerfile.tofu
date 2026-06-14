# OpenTofu's official :minimal image is shell-less, single-arch (amd64), and
# not meant to be run directly. The supported pattern is to copy the binary
# into your own base — we use alpine so the image has a shell and certs.
# Pinned to amd64 (the only arch published) so this works on ARM systems that
# can emulate amd64.
FROM --platform=linux/amd64 ghcr.io/opentofu/opentofu:minimal AS tofu
FROM --platform=linux/amd64 docker.io/library/alpine:3
COPY --from=tofu /usr/local/bin/tofu /usr/local/bin/tofu
ENTRYPOINT ["tofu"]
