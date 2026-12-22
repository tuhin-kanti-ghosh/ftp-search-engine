# --- build ---
FROM golang:1.22-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /bin/ftp-search ./cmd/ftp-search

# --- run (distroless-style minimal) ---
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 app
USER app
COPY --from=build /bin/ftp-search /usr/local/bin/ftp-search
EXPOSE 8080
ENTRYPOINT ["ftp-search"]
CMD ["serve"]
