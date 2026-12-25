# syntax=docker/dockerfile:1
FROM node:22-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
# The landing page shows the recorded results.
COPY bench/results /bench/results
RUN npm run build

FROM golang:1.27.5-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/... && mkdir -p /out/data/pki /out/data/blobs

# Everything: control plane, agent, client and simulator. Used on a laptop.
FROM gcr.io/distroless/static-debian12:nonroot AS tools
COPY --from=build /out/tidegated /out/tidegate-agent /out/tg /out/tidegate-sim /usr/local/bin/
COPY --from=build --chown=nonroot:nonroot /out/data /data
COPY examples /examples
WORKDIR /

# The control plane alone. This is what runs in the cloud.
FROM gcr.io/distroless/static-debian12:nonroot AS tidegated
COPY --from=build /out/tidegated /usr/local/bin/
ENTRYPOINT ["/usr/local/bin/tidegated"]
