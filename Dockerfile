FROM golang:1.27-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /goodnight .

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
 && useradd --uid 10001 goodnight && mkdir /data && chown goodnight /data
COPY --from=build /goodnight /goodnight
COPY audio /audio
ENV DATA_DIR=/data AUDIO_DIR=/audio
USER goodnight
VOLUME /data
EXPOSE 8080
CMD ["/goodnight"]
