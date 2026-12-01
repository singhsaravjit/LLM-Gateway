# Builds either binary: docker build --build-arg APP=gateway|mockllm .
# The build stage runs on the builder's own CPU and cross-compiles for the
# target platform, so `--platform linux/amd64` on an Apple Silicon Mac (ECS
# images) is fast and does not run Go under emulation, where it crashes.
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
ARG APP=gateway
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/app ./cmd/${APP}

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot
ENTRYPOINT ["/app"]
