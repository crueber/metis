# syntax=docker/dockerfile:1

FROM golang:1.27-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
ARG COMMIT=unknown
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" -o /out/metis ./cmd/metis

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata \
	&& addgroup -S -g 10001 metis \
	&& adduser -S -D -H -u 10001 -G metis metis \
	&& mkdir -p /data \
	&& chown -R metis:metis /data

WORKDIR /app

COPY --from=builder /out/metis /usr/local/bin/metis
COPY --chown=metis:metis .env.example /app/.env.example

USER metis

ENV METIS_MODE=server \
	METIS_DATA_DIR=/data \
	METIS_DB_URL=/data/metis.db \
	METIS_ADDR=0.0.0.0:8080 \
	METIS_ADMIN_ADDR=127.0.0.1:9090

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=10s --retries=3 \
	CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/metis"]
CMD ["serve"]
