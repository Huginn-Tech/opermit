FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /cupel ./cmd/cupel

FROM gcr.io/distroless/static:nonroot
COPY --from=build /cupel /cupel
ENTRYPOINT ["/cupel"]
