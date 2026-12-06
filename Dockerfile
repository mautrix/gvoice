FROM golang:1-alpine3.24 AS builder

RUN apk add --no-cache git ca-certificates build-base su-exec olm-dev

COPY . /build
WORKDIR /build
RUN ./build.sh

# Emoji pictures used to stamp reactions on photos (Twemoji, CC-BY 4.0)
FROM alpine:3.24 AS emoji
ADD --checksum=sha256:ffa39215bb14fbedf29743c5e7b897c0a2f06070f27009c6ec716ff080032d19 https://github.com/jdecked/twemoji/archive/refs/tags/v15.1.0.tar.gz /twemoji.tar.gz
RUN mkdir /twemoji && tar -xzf /twemoji.tar.gz -C /twemoji --strip-components=3 twemoji-15.1.0/assets/72x72

FROM alpine:3.24

ENV UID=1337 \
    GID=1337

RUN apk add --no-cache ffmpeg su-exec ca-certificates olm bash jq yq-go curl

COPY --from=builder /build/mautrix-gvoice /usr/bin/mautrix-gvoice
COPY --from=builder /build/docker-run.sh /docker-run.sh
COPY --from=emoji /twemoji /usr/share/twemoji
VOLUME /data

CMD ["/docker-run.sh"]
