FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/goose ./cmd/goose && mkdir /out/data

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/goose /app/goose
COPY --from=build --chown=65532:65532 /out/data /app/data
COPY config.json rules.json /app/
ENTRYPOINT ["/app/goose"]
