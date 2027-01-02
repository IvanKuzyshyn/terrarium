# Control-plane image (terrarium server|gateway|worker|migrate). Build context: platform/
#   docker build -t terrarium-control-plane:local -f deploy/Dockerfile platform
FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /terrarium ./cmd/terrarium

# Built only for `mise run test-isolation`.
FROM build AS isolation
RUN apt-get update && apt-get install -y --no-install-recommends iproute2
COPY config /etc/terrarium
RUN CGO_ENABLED=0 go test -c -tags isolation -o /isolation.test ./internal/isolation
ENTRYPOINT ["/isolation.test", "-test.v", "-test.timeout=10m"]

# The operator's own configuration files: compose.yaml puts their directory in place of this empty stage.
FROM scratch AS custom-config

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /terrarium /terrarium
# Not mounted at run time: a Docker daemon in a VM does not see the repository.
COPY config /etc/terrarium
# The files may be readable by their owner only.
COPY --from=custom-config --chown=nonroot . /etc/terrarium-custom/
RUN ["/terrarium", "config", "check"]
ENTRYPOINT ["/terrarium"]
