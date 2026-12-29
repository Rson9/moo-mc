FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOMAXPROCS=1 GOGC=40 go build -p 1 -trimpath -ldflags="-s -w" -o /out/moo-agent ./cmd/moo-agent

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai
COPY --from=builder /out/moo-agent /usr/local/bin/moo-agent
EXPOSE 18081
ENTRYPOINT ["/usr/local/bin/moo-agent"]
