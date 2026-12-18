# Builds one service binary: docker build --build-arg SERVICE=booking|flight -f deployments/Dockerfile .
FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG SERVICE
RUN test -n "$SERVICE" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/service ./cmd/${SERVICE}

FROM alpine:3.21
RUN adduser -D -u 10001 app
USER app
COPY --from=build /out/service /service
ENTRYPOINT ["/service"]
