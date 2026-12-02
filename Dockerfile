# Builder runs on the build host's arch and cross-compiles for the target,
# so no stage compiles under QEMU emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm AS firststage
ARG TARGETOS TARGETARCH
WORKDIR /image-gatherer
ADD . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -v -o image-gatherer .
FROM gcr.io/distroless/static-debian12
WORKDIR /image-gatherer
COPY --from=firststage /image-gatherer/image-gatherer .
ENTRYPOINT ["/image-gatherer/image-gatherer"]
