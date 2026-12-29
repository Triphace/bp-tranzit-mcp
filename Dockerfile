FROM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /server ./cmd/bp-tranzit-mcp
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /admin ./cmd/transit-admin

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /server /server
# The admin pages are a web service of their own. A container runs them with /admin
# as its command; see docs/admin.md.
COPY --from=build /admin /admin
# What ends the server at once, such as memory running out, can't be caught. Go
# would then print the arguments of each function, and so where someone is.
ENV GOTRACEBACK=none
EXPOSE 8080
ENTRYPOINT ["/server"]
