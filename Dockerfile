# Multi-stage container image for Silt (siltpm CLI + siltpmd sync server)
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-X github.com/piyushgargog/silt/internal/siltpm.version=${VERSION}" -o /out/siltpm ./cmd/siltpm \
 && CGO_ENABLED=0 go build -o /out/siltpmd ./cmd/siltpmd

FROM alpine:3.20
RUN apk add --no-cache ca-certificates git \
 && adduser -D -u 10001 silt
COPY --from=build /out/siltpm /usr/local/bin/siltpm
COPY --from=build /out/siltpmd /usr/local/bin/siltpmd
USER silt
WORKDIR /work
ENTRYPOINT ["siltpm"]
CMD ["--help"]
