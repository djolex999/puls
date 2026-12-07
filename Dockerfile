# ---- build stage ----------------------------------------------------------
# golang:1.22-alpine matches the `go 1.22` directive in go.mod. Alpine keeps
# the builder small; it is thrown away anyway, only /out/puls is copied out.
FROM golang:1.22-alpine AS build

WORKDIR /src

# WHY copy go.mod and go.sum first: each Docker instruction is a cached layer.
# While the module files do not change, `go mod download` is reused even when
# the source changes, so editing code does not re-download dependencies.
COPY go.mod go.sum ./
RUN go mod download

# Source comes after the dependency layer for the same layer-cache reason.
# .dockerignore keeps .git, docs and local config out of the build context.
COPY . .

# WHY CGO_ENABLED=0: a pure-Go static binary needs no libc, so it runs in the
# minimal runtime below.
# WHY the flags: -trimpath keeps local build paths out of the binary, and
# -s -w strip the symbol table and DWARF data to make it smaller.
# WHY mkdir: `go build -o` does not create the parent directory itself.
RUN mkdir -p /out && \
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/puls ./cmd/puls

# ---- runtime stage --------------------------------------------------------
# distroless/static-debian12:nonroot is the smallest safe runtime for puls.
# WHY not scratch: puls makes HTTPS requests, so it needs a CA bundle; this
# image ships /etc/ssl/certs/ca-certificates.crt. WHY distroless over alpine:
# no shell or package manager to attack, and the :nonroot tag already runs as
# UID 65532, so no extra USER directive is needed.
FROM gcr.io/distroless/static-debian12:nonroot

# Only the static binary is copied; nothing from the builder ships.
COPY --from=build /out/puls /puls

ENTRYPOINT ["/puls"]
# Default command. The config is mounted at run time, never baked into the
# image; override this by passing a full command after the image name.
CMD ["check", "/config/sites.yaml"]
