FROM --platform=$BUILDPLATFORM golang:1.22.12-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY doc.go errors.go sqlgunyu.go ./
COPY internal ./internal
COPY locales ./locales
COPY pkg ./pkg
COPY examples/docker_mysql ./examples/docker_mysql
ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /sql-gunyu-demo ./examples/docker_mysql

FROM mysql:8.4.10
COPY --from=build /sql-gunyu-demo /usr/local/bin/sql-gunyu-demo
USER mysql
ENV GOMEMLIMIT=96MiB
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/sql-gunyu-demo"]
