# Build image: golang:1.26-alpine
FROM golang:1.26-alpine AS build

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -o ./build/gau ./cmd/gau

# Release image: alpine:3.21
FROM alpine:3.21

RUN apk -U upgrade --no-cache && apk add --no-cache ca-certificates
COPY --from=build /app/build/gau /usr/local/bin/gau

RUN adduser -D gau && mkdir -p /home/gau && chown gau:gau /home/gau

WORKDIR /home/gau
USER gau
ENTRYPOINT ["gau"]
