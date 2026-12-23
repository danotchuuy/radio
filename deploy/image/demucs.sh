#!/bin/sh
# demucs.cpp with mimalloc: musl's own allocator made it about a third slower
# (81 s against 60 s for 30 s of audio on the build host, the same as a glibc
# build). Only demucs gets it; the rest of the image keeps musl's.
LD_PRELOAD=/usr/lib/libmimalloc.so.2 exec /usr/local/libexec/demucs_mt.cpp.main "$@"
