# The bwf box image: bwfd, bwf and restic on distroless (contracts §27.8).
# No RUN step: built for amd64 and arm64 without emulation.
#
# Built by scripts/release.sh (step "images") from a staged context
# directory holding exactly: linux-ARCH/{bwfd,bwf}, restic/linux-ARCH/restic,
# licenses/ and rootfs/data (an empty directory, mode 0700). BASE is the
# distroless image pinned by digest (scripts/release.sh, DECISIONS.md).
ARG BASE
FROM ${BASE}
ARG TARGETARCH
ARG VERSION
ARG COMMIT
COPY --chmod=0755 linux-${TARGETARCH}/bwfd linux-${TARGETARCH}/bwf /usr/bin/
COPY --chmod=0755 restic/linux-${TARGETARCH}/restic /usr/libexec/bwf/restic
COPY licenses/ /usr/share/doc/bwf/
# rootfs/ holds one empty directory, data, mode 0700: copied into /, it
# becomes /data with that mode (a COPY into /data/ would only set the
# mode of what is inside, leaving /data 0755).
COPY --chown=65532:65532 rootfs/ /
# bwfd and bwf find the data directory (and the socket in it) here, so
# "docker exec bwf bwf status" needs no flags. restic is found next to
# bwfd (/usr/libexec/bwf/restic); BWF_RESTIC is left unset so that a user
# can point it at their own.
ENV BWF_DATA=/data
USER 65532:65532
VOLUME ["/data"]
# UDP 41820: WireGuard and probes. TCP 8420: the web UI (HTTPS).
EXPOSE 41820/udp 8420/tcp
ENTRYPOINT ["/usr/bin/bwfd"]
LABEL org.opencontainers.image.title="bwf" \
      org.opencontainers.image.description="Backup With Friends box (bwfd)" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.licenses="MIT AND BSD-2-Clause AND BSD-3-Clause AND Apache-2.0"
