# Stage 1: build a static binary. Module downloads are cached in their own layer.
# The builder uses the same Debian release (trixie) as the runtime image; see the cgo note below.
# The tag is written out so Dependabot can update it; keep it on the Go version in go.mod.
FROM golang:1.27.5-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

# Stage 2: minimal runtime: no shell or package manager, runs as a non-root user.
# The binary is fully static (CGO_ENABLED=0), so `static` needs no libc. If you add a dependency that
# needs cgo, drop CGO_ENABLED=0 and switch to gcr.io/distroless/base-debian13:nonroot (glibc), or
# cc-debian13 for C++ libraries; the Debian builder above links against the same glibc.
# Keep the Debian release in the tag: Dependabot won't move static-debian13 to a future Debian 14.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/server /server
USER nonroot:nonroot
# 8080 serves the API; 9090 is the management port (health probes, metrics and the log level), never routed by an
# ingress.
EXPOSE 8080 9090
ENTRYPOINT ["/server"]
