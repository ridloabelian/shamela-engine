# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=v0.1.0
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/shamela-engine ./cmd/shamela-engine

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata wget \
    && addgroup -S shamela \
    && adduser -S -G shamela shamela \
    && mkdir -p /data \
    && chown -R shamela:shamela /data

COPY --from=builder /out/shamela-engine /usr/local/bin/shamela-engine

USER shamela
WORKDIR /data

ENV SHAMELA_DB=/data/shamela.db
VOLUME ["/data"]
EXPOSE 8090

HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8090/health >/dev/null || exit 1

ENTRYPOINT ["/usr/local/bin/shamela-engine"]
CMD ["serve", "--listen", ":8090"]
