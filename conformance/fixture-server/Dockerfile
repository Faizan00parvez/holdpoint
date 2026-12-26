FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY conformance/fixture-server ./conformance/fixture-server
RUN CGO_ENABLED=0 GOOS=linux go build -o /fixture-server ./conformance/fixture-server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /fixture-server /fixture-server
EXPOSE 8080
ENTRYPOINT ["/fixture-server"]
