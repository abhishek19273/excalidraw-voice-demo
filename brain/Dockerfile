FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /brain .

# No shell and no package manager: the program, the CA certificates, and a user
# that is not root.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /brain /brain
CMD ["/brain"]
