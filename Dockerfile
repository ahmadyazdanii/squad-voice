# squadvoice-relay: the private relay server (docs/12-relay.md).
# Build:  docker build -t squadvoice-relay .
# Run:    docker run -d --name relay -p 7788:7788/udp -v squadvoice-relay:/var/lib/squadvoice-relay squadvoice-relay run
# First:  docker run --rm -v squadvoice-relay:/var/lib/squadvoice-relay squadvoice-relay init --public YOUR.IP

FROM golang:1.27-alpine@sha256:5f45016684b61f62471a0fb44e9f5db16a4583df2cd2897c8e601123415c124d AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/squadvoice-relay ./cmd/squadvoice-relay
# The data directory, owned by the unprivileged user and private to it.
RUN mkdir -p /out/data && chmod 0700 /out/data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /out/squadvoice-relay /usr/local/bin/squadvoice-relay
COPY --from=build --chown=65532:65532 /out/data /var/lib/squadvoice-relay
USER 65532:65532
VOLUME /var/lib/squadvoice-relay
EXPOSE 7788/udp
ENTRYPOINT ["/usr/local/bin/squadvoice-relay"]
CMD ["run"]
