# The image of lightness, built by GoReleaser: the binaries of each platform
# are already compiled and sit in the build context under $TARGETPLATFORM.
FROM --platform=$BUILDPLATFORM alpine:3 AS ocr

# The models of indecis-ocr, with which the plugin library reads scanned
# pages. They are under CC BY-SA 4.0: the notice goes with them.
ADD --checksum=sha256:d9bc477dd271e88853cbb1b40cfbb287df701b6c62835e7d45d373aa00a58579 \
    https://github.com/beewii/indecis-ocr/releases/download/v0.3.0/indecis-ocr-models-v0.3.0.tar.gz /models.tar.gz
RUN mkdir /ocr \
    && tar -xzf /models.tar.gz -C /ocr --no-same-owner \
    && printf 'Models of indecis-ocr v0.3.0, https://github.com/beewii/indecis-ocr\nUnmodified. License: CC BY-SA 4.0, https://creativecommons.org/licenses/by-sa/4.0/\n' > /ocr/NOTICE \
    && chmod -R a+rX /ocr

FROM alpine:3

ARG TARGETPLATFORM
ARG VERSION=dev

# Certificates for the identity providers, the model providers and the
# storages, and pdftotext and pdftoppm, with which the plugin library reads
# PDF files. An
# unprivileged user owns the data directory.
RUN apk add --no-cache ca-certificates tzdata poppler-utils \
    && adduser -D -H -u 10001 lightness \
    && mkdir /data \
    && chown lightness:lightness /data

COPY $TARGETPLATFORM/lightness /usr/local/bin/lightness

# The server plugins, and a descriptor for each, their checksums pinned at
# build time. They start only when LIGHTNESS_PLUGINS_DIR names
# /etc/lightness/plugins, or a directory of your own descriptors. web-search
# expects a SearXNG instance reachable as http://searxng:8080: write your
# own descriptor for another address. library keeps its index in /data/library
# and looks for an embeddings model in /models/embeddings: mount one there, or
# it searches by words only. See docs/plugins.md.
COPY --from=ocr /ocr /usr/local/share/lightness/ocr
COPY $TARGETPLATFORM/render-pdf $TARGETPLATFORM/web-search $TARGETPLATFORM/library /usr/local/lib/lightness/plugins/
RUN mkdir -p /etc/lightness/plugins \
    && cd /usr/local/lib/lightness/plugins \
    && for plugin in render-pdf web-search library; do \
         printf 'id: %s\npath: /usr/local/lib/lightness/plugins/%s\nsha256: %s\nversion: "%s"\n' \
           "$plugin" "$plugin" "$(sha256sum "$plugin" | cut -d' ' -f1)" "$VERSION" \
           > "/etc/lightness/plugins/$plugin.yaml"; \
       done \
    && printf 'network:\n  ports: [80, 443, 8080]\n  allowed_hosts: [searxng]\nsettings:\n  searxng_url: http://searxng:8080\n  language: fr\n' \
         >> /etc/lightness/plugins/web-search.yaml \
    && printf 'data_dir: /data/library\nread_only: [/usr/bin/pdftotext, /usr/bin/pdftoppm, /usr/local/share/lightness/ocr, /models/embeddings]\noptional:\n  /models/embeddings: Aucun modèle d\047embeddings n\047est installé. La recherche dans les documents se fait par les mots seulement.\nsettings:\n  pdftotext: /usr/bin/pdftotext\n  pdftoppm: /usr/bin/pdftoppm\n  ocr_dir: /usr/local/share/lightness/ocr\n  model_dir: /models/embeddings\nlimits:\n  memory_bytes: 274877906944\n  resident_bytes: 734003200\n  cpu_unlimited: true\n' \
         >> /etc/lightness/plugins/library.yaml

USER lightness
WORKDIR /data

# The database lives in the volume. Everything else comes from LIGHTNESS_*
# variables: see docs/operations.md.
ENV LIGHTNESS_HTTP_ADDRESS=:3000 \
    LIGHTNESS_STORAGE_DATABASE_DSN=/data/lightness.sqlite

VOLUME /data
EXPOSE 3000

HEALTHCHECK --interval=30s --timeout=3s --start-period=10s \
    CMD wget -q -O /dev/null http://127.0.0.1:3000/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/lightness"]
