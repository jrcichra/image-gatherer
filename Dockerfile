# The Go binary is prebuilt per target architecture on the CI runner (see
# .github/workflows/build.yml), so no stage compiles anything here — Docker
# just packages the right binary. Keeps builds fast and cacheable.
FROM gcr.io/distroless/static-debian12

# Provided automatically by buildx per target platform
ARG TARGETARCH

WORKDIR /image-gatherer
COPY bin/image-gatherer-${TARGETARCH} /image-gatherer/image-gatherer

ENTRYPOINT ["/image-gatherer/image-gatherer"]