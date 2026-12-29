# The Go binary is prebuilt per target architecture on the CI runner (see
# .github/workflows/build.yml), so no stage compiles anything here — Docker
# just packages the right binary. Keeps builds fast and cacheable.
FROM gcr.io/distroless/static-debian12

# Provided automatically by buildx per target platform
ARG TARGETARCH

WORKDIR /image-gatherer
COPY bin/image-gatherer-${TARGETARCH} /image-gatherer/image-gatherer

# Metrics endpoint (-metrics-addr, default :9090)
EXPOSE 9090

ENTRYPOINT ["/image-gatherer/image-gatherer"]