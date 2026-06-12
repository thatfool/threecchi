FROM docker.io/library/golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /threecchi .

FROM scratch
COPY --from=build /threecchi /threecchi
EXPOSE 9000
VOLUME /data
ENTRYPOINT ["/threecchi"]
