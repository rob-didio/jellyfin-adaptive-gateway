FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod VERSION *.go ./
RUN CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o /gateway . && mkdir /state

FROM scratch
LABEL org.opencontainers.image.licenses="GPL-3.0-only"
COPY LICENSE /LICENSE
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=1000:1000 /state /state
COPY --from=build /gateway /gateway
USER 1000:1000
EXPOSE 18098
ENTRYPOINT ["/gateway"]
CMD ["-listen", "0.0.0.0:18098", "-upstream", "http://jellyfin:8096", "-state", "/state"]
