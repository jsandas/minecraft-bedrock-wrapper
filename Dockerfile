FROM golang AS builder

COPY . /go/src

WORKDIR /go/src

RUN go build -o /minecraft-bedrock-wrapper ./cmd/minecraft-bedrock-wrapper


FROM debian:bookworm

ARG MINECRAFT_VERSION=1.26.70.3

ENV DEBIAN_FRONTEND=noninteractive
ENV APP_DIR=/opt/minecraft
ENV MINECRAFT_VERSION=${MINECRAFT_VERSION}
ENV PORT=19132

# Minecraft bedrock server requires libcurl
RUN apt-get update && apt-get upgrade -y \
    && apt-get install -y ca-certificates \
    && apt-get autoremove -y \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -d ${APP_DIR} -s /bin/bash minecraft \
    && chown -R minecraft ${APP_DIR}

WORKDIR ${APP_DIR}

COPY --from=builder /minecraft-bedrock-wrapper /minecraft-bedrock-wrapper
COPY --from=itzg/mc-monitor /mc-monitor /usr/local/bin/mc-monitor

RUN chown -R minecraft ${APP_DIR}

USER minecraft

EXPOSE 19132
EXPOSE 19132/udp
EXPOSE 19133/udp
EXPOSE 7551/udp

ENTRYPOINT ["/minecraft-bedrock-wrapper"]
