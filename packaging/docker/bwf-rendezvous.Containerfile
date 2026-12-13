# The meeting point image: bwf-rendezvous on distroless (contracts
# §27.8.2, docs/self-hosting.md "Option C: the Docker image").
# No RUN step: built for amd64 and arm64 without emulation.
#
# Built by scripts/release.sh (step "images") from a staged context
# directory holding exactly: linux-ARCH/bwf-rendezvous, licenses/ and
# rootfs/data (an empty directory, mode 0700). BASE is the distroless
# image pinned by digest.
ARG BASE
FROM ${BASE}
ARG TARGETARCH
ARG VERSION
ARG COMMIT
COPY --chmod=0755 linux-${TARGETARCH}/bwf-rendezvous /usr/bin/
COPY licenses/ /usr/share/doc/bwf-rendezvous/
# rootfs/ holds one empty directory, data, mode 0700: copied into /, it
# becomes /data with that mode (a COPY into /data/ would only set the
# mode of what is inside, leaving /data 0755).
COPY --chown=65532:65532 rootfs/ /
# Only the certificate cache of the built-in HTTPS (--acme-domain) is
# kept in /data.
ENV BWF_RV_ACME_CACHE=/data/acme
USER 65532:65532
VOLUME ["/data"]
# TCP 8080: the API over plain HTTP, behind a TLS proxy. UDP 41821 and
# 41822: the two echo ports.
EXPOSE 8080/tcp 41821/udp 41822/udp
ENTRYPOINT ["/usr/bin/bwf-rendezvous"]
CMD ["--http", ":8080"]
LABEL org.opencontainers.image.title="bwf-rendezvous" \
      org.opencontainers.image.description="Backup With Friends meeting point server" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.source="https://github.com/BackupWithFriends/bwf" \
      org.opencontainers.image.licenses="MIT AND BSD-3-Clause"
