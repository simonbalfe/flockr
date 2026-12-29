FROM debian:bookworm-slim

ARG PI_VERSION=1.12.0
ARG FLOCKR_UID=10001
ARG SBX_INSTALL_URL=

RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    git \
    tmux \
    unzip \
    && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg | dd of=/usr/share/keyrings/githubcli-archive-keyring.gpg \
    && chmod go+r /usr/share/keyrings/githubcli-archive-keyring.gpg \
    && echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" > /etc/apt/sources.list.d/github-cli.list \
    && apt-get update && apt-get install -y --no-install-recommends gh \
    && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL https://bun.sh/install | BUN_INSTALL=/usr/local bash \
    && ln -sf /usr/local/bin/bun /usr/local/bin/node \
    && BUN_INSTALL=/usr/local bun install -g "@earendil-works/pi-coding-agent@${PI_VERSION}" \
    && test "$(pi --version)" = "${PI_VERSION}"

RUN WORKERD_TGZ=$(curl -fsSL https://registry.npmjs.org/@cloudflare/workerd-linux-64/latest | sed -n 's/.*"tarball":"\([^"]*\)".*/\1/p') \
    && mkdir -p /tmp/wk \
    && curl -fsSL "$WORKERD_TGZ" | tar -xz -C /tmp/wk \
    && mv /tmp/wk/package/bin/workerd /usr/local/bin/workerd \
    && chmod 755 /usr/local/bin/workerd \
    && rm -rf /tmp/wk

RUN if [ -n "$SBX_INSTALL_URL" ]; then curl -fsSL "$SBX_INSTALL_URL" | SBX_INSTALL_DIR=/usr/local/bin sh; fi

RUN useradd --uid "${FLOCKR_UID}" --user-group --create-home --shell /bin/bash flockr \
    && install -d -o flockr -g flockr /app /app/data \
    && install -d -o flockr -g flockr -m 700 /home/flockr/.pi /home/flockr/.pi/agent

WORKDIR /app
COPY clankr-linux-amd64 /usr/local/bin/clankr
COPY scripts/pi-infer.ts /app/scripts/pi-infer.ts
COPY web/dist /app/web/dist

ENV HOST=0.0.0.0
ENV PORT=8787
ENV WEBHOOK_PORT=8789
ENV CLANKR_WEB_DIR=/app/web/dist
ENV WORKERD_BIN=/usr/local/bin/workerd
ENV FLOCKR_STATE_DIR=/home/flockr/.pi/agent
ENV NODE_PATH=/usr/local/install/global/node_modules
ENV PATH="/usr/local/bin:/usr/bin:/bin"

USER flockr

EXPOSE 8787 8789 8791
CMD ["/usr/local/bin/clankr"]
