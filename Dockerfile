# The image of lightness, built by GoReleaser: the binary of each platform
# is already compiled and sits in the build context under $TARGETPLATFORM.
FROM alpine:3

ARG TARGETPLATFORM

# Certificates for the identity providers, the model providers and the
# storages, and pdftotext for the PDF files of the knowledge bases. An
# unprivileged user owns the data directory.
RUN apk add --no-cache ca-certificates tzdata poppler-utils \
    && adduser -D -H -u 10001 lightness \
    && mkdir /data \
    && chown lightness:lightness /data

COPY $TARGETPLATFORM/lightness /usr/local/bin/lightness

USER lightness
WORKDIR /data

# The database lives in the volume. Everything else comes from LIGHTNESS_*
# variables: see docs/operations.md.
ENV LIGHTNESS_HTTP_ADDRESS=:3000 \
    LIGHTNESS_STORAGE_DATABASE_DSN=/data/lightness.sqlite \
    LIGHTNESS_KNOWLEDGE_DIR=/data/knowledge

VOLUME /data
EXPOSE 3000

HEALTHCHECK --interval=30s --timeout=3s --start-period=10s \
    CMD wget -q -O /dev/null http://127.0.0.1:3000/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/lightness"]
