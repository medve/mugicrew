FROM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git && rm -rf /var/lib/apt/lists/* && useradd --create-home --uid 1001 worker
COPY --chmod=0555 claude /usr/local/bin/claude
RUN install -d -m 0755 /etc/claude-code
COPY --chmod=0444 managed-settings.json /etc/claude-code/managed-settings.json
USER worker
ENV HOME=/home/worker
WORKDIR /home/worker
CMD ["sleep","infinity"]
COPY --chmod=0555 bd parity-check /usr/local/bin/
