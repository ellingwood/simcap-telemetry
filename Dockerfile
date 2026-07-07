# Builds all three simcap-telemetry binaries into one small runtime image.
# Which binary a container runs is chosen by the compose service's command.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -ldflags "-X github.com/austinellingwood/simcap-telemetry/internal/version.Version=${VERSION}" -o /out/simcap-server ./cmd/server \
 && CGO_ENABLED=0 go build -ldflags "-X github.com/austinellingwood/simcap-telemetry/internal/version.Version=${VERSION}" -o /out/simcap-relay ./cmd/relay \
 && CGO_ENABLED=0 go build -ldflags "-X github.com/austinellingwood/simcap-telemetry/internal/version.Version=${VERSION}" -o /out/simcap-replay ./cmd/replay

# alpine (not distroless) so the lm service can run a shell loop and
# healthchecks can use busybox wget.
FROM alpine:3.22
COPY --from=build /out/simcap-server /out/simcap-relay /out/simcap-replay /usr/local/bin/
CMD ["simcap-server"]
