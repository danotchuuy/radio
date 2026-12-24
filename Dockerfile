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

# --- demucs.cpp, for optional vocal separation before lyric sync ------------
# github.com/sevagh/demucs.cpp (MIT), a C++ port of Demucs v4 that needs no
# Python. Only the multi-threaded program; the model is mounted at run time
# (LYRICS_SYNC_SEPARATION_MODEL) and is not in the image: the Demucs weights
# are not licensed for commercial use (deploy/lyrics/README.md). Upstream
# builds with -march=native, which would crash on an older CPU than the build
# host's; built here for x86-64-v3 (AVX2, 2013 on), like whisper-cli.
FROM alpine:3.22 AS demucs
RUN apk add --no-cache build-base cmake git openblas-dev
ARG DEMUCS_CPP_COMMIT=4edae497a114de1ccb17ac9b4a2b8fc0144714d7
RUN git clone https://github.com/sevagh/demucs.cpp /src \
 && cd /src && git checkout -q ${DEMUCS_CPP_COMMIT} && git submodule update -q --init --recursive
WORKDIR /src
ARG BUILD_JOBS=6
RUN sed -i 's/-march=native/-march=x86-64-v3/' CMakeLists.txt \
 && cmake -B build -DCMAKE_BUILD_TYPE=Release -DUSE_OPENBLAS=ON \
 && cmake --build build -j ${BUILD_JOBS} --target demucs_mt.cpp.main \
 && strip build/demucs_mt.cpp.main

# --- Lyrics service images (radio -mode=lyrics) -----------------------------
# Not part of the default image. Built with `make lyrics-image`, i.e.
# --target lyrics. It hears the words in speech files the worker sends
# (LYRICS_SYNC_URL) and needs no database, bucket or site settings. See
# deploy/lyrics/README.md.

# whisper.cpp with every x86-64 CPU variant, the best one picked at start, so
# a newer CPU (AVX-512, AVX-VNNI) is used fully.
FROM alpine:3.22 AS whisper-cpu-all
RUN apk add --no-cache build-base cmake git
ARG WHISPER_CPP_VERSION=v1.9.6
# Each CPU variant is a large compile; an unlimited -j runs a 16 GiB build
# host out of memory.
ARG BUILD_JOBS=6
RUN git clone --depth 1 --branch ${WHISPER_CPP_VERSION} https://github.com/ggml-org/whisper.cpp /src
WORKDIR /src
RUN cmake -B build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=ON \
      -DGGML_NATIVE=OFF -DGGML_BACKEND_DL=ON -DGGML_CPU_ALL_VARIANTS=ON -DGGML_OPENMP=OFF \
      -DWHISPER_BUILD_TESTS=OFF -DWHISPER_BUILD_SERVER=OFF \
      -DCMAKE_INSTALL_RPATH='$ORIGIN' -DCMAKE_BUILD_WITH_INSTALL_RPATH=ON \
 && cmake --build build -j ${BUILD_JOBS} --config Release \
 && mkdir -p /opt/whisper \
 && cp build/bin/whisper-cli /opt/whisper/ \
 && find build -name 'lib*.so*' -exec cp -a {} /opt/whisper/ \; \
 && strip /opt/whisper/whisper-cli /opt/whisper/*.so

FROM alpine:3.22 AS lyrics
# ffmpeg: the worker sends the whole track (v2), converted here for
# separation and for whisper. openblas, libgomp, mimalloc2: demucs.cpp.
RUN apk add --no-cache ca-certificates libstdc++ ffmpeg openblas libgomp mimalloc2 \
 && addgroup -S -g 10001 radio \
 && adduser -S -u 10001 -G radio -h /home/radio radio
COPY --from=whisper-cpu-all /opt/whisper/ /opt/whisper/
COPY --from=demucs /src/build/demucs_mt.cpp.main /usr/local/libexec/demucs_mt.cpp.main
COPY deploy/image/demucs.sh /usr/local/bin/demucs_mt.cpp.main
COPY --from=build /out/radio /usr/local/bin/radio
USER 10001:10001
WORKDIR /home/radio
ENV MODE=lyrics LISTEN_ADDR=:8090 WHISPER_PATH=/opt/whisper/whisper-cli
EXPOSE 8090
ENTRYPOINT ["/usr/local/bin/radio", "-mode=lyrics"]

# --- Runtime -----------------------------------------------------------------
FROM alpine:3.22
# ffmpeg: upload conversion in worker mode. chromaprint: fpcalc, for the
# duplicate check on upload. curl: health check and site guard.
# libstdc++: whisper-cli. openblas, libgomp, mimalloc2: demucs.cpp (vocal separation).
RUN apk add --no-cache ca-certificates tzdata ffmpeg chromaprint curl libstdc++ openblas libgomp mimalloc2 \
 && addgroup -S -g 10001 radio \
 && adduser -S -u 10001 -G radio -h /home/radio radio
COPY --from=build /out/radio /usr/local/bin/radio
COPY --from=whisper /src/build/bin/whisper-cli /usr/local/bin/whisper-cli
COPY --from=demucs /src/build/demucs_mt.cpp.main /usr/local/libexec/demucs_mt.cpp.main
COPY deploy/image/demucs.sh /usr/local/bin/demucs_mt.cpp.main
COPY deploy/image/entrypoint.sh /usr/local/bin/radio-entrypoint
COPY deploy/image/healthcheck.sh /usr/local/bin/radio-healthcheck
RUN chmod 0755 /usr/local/bin/radio-entrypoint /usr/local/bin/radio-healthcheck /usr/local/bin/demucs_mt.cpp.main
USER 10001:10001
WORKDIR /home/radio
ENV LISTEN_ADDR=:8080
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD ["/usr/local/bin/radio-healthcheck"]
ENTRYPOINT ["/usr/local/bin/radio-entrypoint"]
# Override with -mode=web or -mode=worker (or set MODE).
CMD []
