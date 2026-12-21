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

# --- whisper.cpp, for automatic lyric sync ----------------------------------
# Only the command-line program; the model is mounted at run time
# (LYRICS_SYNC_MODEL). Built for any x86-64 CPU with AVX2 (2013 on), not for
# whatever the build host has. DTW timestamps were checked against v1.9.6.
FROM alpine:3.22 AS whisper
RUN apk add --no-cache build-base cmake git
ARG WHISPER_CPP_VERSION=v1.9.6
RUN git clone --depth 1 --branch ${WHISPER_CPP_VERSION} https://github.com/ggml-org/whisper.cpp /src
WORKDIR /src
RUN cmake -B build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
      -DGGML_NATIVE=OFF -DGGML_AVX=ON -DGGML_AVX2=ON -DGGML_FMA=ON -DGGML_F16C=ON -DGGML_OPENMP=OFF \
      -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_SERVER=OFF \
 && cmake --build build -j --config Release --target whisper-cli \
 && strip build/bin/whisper-cli

# --- Runtime -----------------------------------------------------------------
FROM alpine:3.22
# ffmpeg: upload conversion in worker mode. curl: health check and site guard.
# libstdc++: whisper-cli.
RUN apk add --no-cache ca-certificates tzdata ffmpeg curl libstdc++ \
 && addgroup -S -g 10001 radio \
 && adduser -S -u 10001 -G radio -h /home/radio radio
COPY --from=build /out/radio /usr/local/bin/radio
COPY --from=whisper /src/build/bin/whisper-cli /usr/local/bin/whisper-cli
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
