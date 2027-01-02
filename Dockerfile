FROM golang:1.27-bookworm AS builder

WORKDIR /go/src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN go build -o /minecraft-bedrock-wrapper ./cmd/minecraft-bedrock-wrapper


FROM debian:bookworm

ARG MINECRAFT_VERSION=1.26.70.3

ENV DEBIAN_FRONTEND=noninteractive
ENV APP_DIR=/opt/minecraft
ENV MINECRAFT_VERSION=${MINECRAFT_VERSION}
ENV PORT=19132

# Minecraft Bedrock Dedicated Server requires libcurl4 (and ca-certificates for HTTPS downloads)
RUN apt-get update && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends ca-certificates libcurl4 \
    && apt-get autoremove -y \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -d ${APP_DIR} -s /bin/bash minecraft \
    && chown -R minecraft ${APP_DIR}

WORKDIR ${APP_DIR}

COPY --from=builder /minecraft-bedrock-wrapper /minecraft-bedrock-wrapper
COPY --from=itzg/mc-monitor:1.22.0 /mc-monitor /usr/local/bin/mc-monitor

RUN chown -R minecraft ${APP_DIR}

USER minecraft

EXPOSE 8080
EXPOSE 19132
EXPOSE 19132/udp
EXPOSE 19133/udp
EXPOSE 7551/udp

HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 \
    CMD /usr/local/bin/mc-monitor status-bedrock --host 127.0.0.1 --port ${PORT}

ENTRYPOINT ["/minecraft-bedrock-wrapper"]
