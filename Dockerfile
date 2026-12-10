# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27.4 AS builder
WORKDIR /src

ARG TARGETOS=linux
ARG TARGETARCH=amd64

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/dossier ./cmd/dossier

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/dossier /dossier

ENV PORT=8080
ENV DOSSIER_BLOCK_PRIVATE_IPS=true
EXPOSE 8080

ENTRYPOINT ["/dossier"]
CMD ["serve"]
