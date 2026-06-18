FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /threecchi ./cmd/threecchi

FROM scratch
COPY --from=build /threecchi /threecchi
EXPOSE 9000
VOLUME /data
ENTRYPOINT ["/threecchi"]
