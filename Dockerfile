# Reproducible B-tree vs LSM benchmark for "The Write Path".
# Build:  docker build -t writepath-bench .
# Run:    docker run --rm writepath-bench -engine pebble -n 1000000
#         docker run --rm writepath-bench -engine bolt   -n 1000000
FROM golang:1.25-bookworm
WORKDIR /app
COPY main.go .
RUN go mod init writepathbench \
 && go get github.com/cockroachdb/pebble@latest \
 && go get go.etcd.io/bbolt@latest \
 && go mod tidy \
 && CGO_ENABLED=0 go build -o /usr/local/bin/bench .
ENTRYPOINT ["/usr/local/bin/bench"]
