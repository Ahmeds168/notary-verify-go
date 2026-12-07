# Build a static binary, then ship it in a minimal image with no shell.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /notary-verify ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /notary-verify /notary-verify
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/notary-verify"]
