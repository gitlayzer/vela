# syntax=docker/dockerfile:1
# Both build stages run on the builder. Only the static Go binary changes per target.
FROM --platform=$BUILDPLATFORM node:24-alpine AS ui
WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci --no-audit --no-fund
COPY frontend ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY VERSION *.go ./
COPY client ./client
COPY migrations ./migrations
COPY --from=ui /src/public ./public
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags='-s -w' -o /out/vela . && \
    mkdir -p /out/tmp && chmod 1777 /out/tmp

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/ /
COPY LICENSE THIRD-PARTY-NOTICES.txt /licenses/
USER 65532:65532
# Only the console is enabled by default. For the opt-in SDK pair see docs/nacos.md.
EXPOSE 8790
ENTRYPOINT ["/vela"]
CMD ["-listen", "0.0.0.0:8790", "-tls-cert", "/tls/tls.crt", "-tls-key", "/tls/tls.key"]
