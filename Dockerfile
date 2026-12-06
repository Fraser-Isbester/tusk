# Runtime image for tuskd, built by GoReleaser (dockers_v2). GoReleaser places
# the pre-built static binaries in the build context under $TARGETPLATFORM, so
# nothing is compiled here.
#
# distroless/static provides CA certificates, tzdata and a nonroot user
# (65532), and nothing else: no shell, no kubectl, no ssh. Only direct
# connections are supported; connect.via kube-port-forward/exec cannot work.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

ARG TARGETPLATFORM

COPY $TARGETPLATFORM/tuskd /usr/bin/tuskd

ENV TUSK_CONFIG=/etc/tusk/config.yaml
USER 65532:65532
ENTRYPOINT ["/usr/bin/tuskd"]
