# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# migrations are go:embed-ed, so the binary is self-contained
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/controlplane ./cmd/controlplane

FROM alpine:3.20
RUN apk add --no-cache ca-certificates
COPY --from=build /out/controlplane /usr/local/bin/controlplane
# runs as root so it can reach the mounted Docker socket; config path passed as arg
ENTRYPOINT ["controlplane", "/config.prod.yaml"]
