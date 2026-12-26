FROM --platform=$BUILDPLATFORM node:24-alpine AS ui
WORKDIR /ui
COPY web/package*.json ./
RUN npm ci
COPY web/ .
RUN npm run build

FROM --platform=$BUILDPLATFORM tonistiigi/xx:1.10.0 AS xx
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
COPY --from=xx / /
RUN apk add --no-cache clang lld
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY *.go ./
COPY --from=ui /ui/dist ./web/dist
ARG TARGETPLATFORM
RUN xx-apk add --no-cache gcc musl-dev
RUN CGO_ENABLED=1 xx-go build -trimpath -o /cn-link . && xx-verify /cn-link

FROM --platform=$BUILDPLATFORM alpine:3.23 AS geo
COPY geo-download.sh /geo-download.sh
RUN sh /geo-download.sh

FROM alpine:3.23
COPY --from=geo /geo /usr/share/cn-link/geo
RUN apk upgrade --no-cache && apk add --no-cache ca-certificates iproute2 nftables
WORKDIR /srv
COPY --from=build /cn-link /usr/local/bin/cn-link
COPY LICENSE docs/licenses/ /usr/share/licenses/cn-link/
ARG CN_LINK_VERSION=dev
ENV CN_LINK_VERSION=$CN_LINK_VERSION
ENTRYPOINT ["cn-link"]
