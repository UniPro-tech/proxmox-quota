FROM golang:1.26.11-bookworm AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /out/quota ./cmd/quota

FROM alpine:3.24
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/quota /usr/local/bin/quota
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/quota"]
