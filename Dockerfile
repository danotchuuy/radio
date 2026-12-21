# syntax=docker/dockerfile:1
# One image for both sites and both modes: `radio -mode=web|worker|all`.

# --- Front end ---------------------------------------------------------------
FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

# --- Binary (front end embedded from web/dist) -------------------------------
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=web /src/web/ ./web/
RUN rm -rf ./web/node_modules
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/radio ./cmd/radio

# --- Runtime -----------------------------------------------------------------
FROM alpine:3.22
# ffmpeg: upload conversion in worker mode. curl: health check and site guard.
RUN apk add --no-cache ca-certificates tzdata ffmpeg curl \
 && addgroup -S -g 10001 radio \
 && adduser -S -u 10001 -G radio -h /home/radio radio
COPY --from=build /out/radio /usr/local/bin/radio
COPY deploy/image/entrypoint.sh /usr/local/bin/radio-entrypoint
COPY deploy/image/healthcheck.sh /usr/local/bin/radio-healthcheck
RUN chmod 0755 /usr/local/bin/radio-entrypoint /usr/local/bin/radio-healthcheck
USER 10001:10001
WORKDIR /home/radio
ENV LISTEN_ADDR=:8080
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD ["/usr/local/bin/radio-healthcheck"]
ENTRYPOINT ["/usr/local/bin/radio-entrypoint"]
# Override with -mode=web or -mode=worker (or set MODE).
CMD []
