FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/paymentd ./cmd/paymentd

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata && adduser -D -H -u 10001 appuser
COPY --from=build /out/paymentd /usr/local/bin/paymentd
USER appuser
EXPOSE 8080
ENTRYPOINT ["paymentd"]