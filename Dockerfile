FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /storefront ./cmd/storefront

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /storefront /storefront
EXPOSE 8000
ENTRYPOINT ["/storefront"]
CMD ["serve"]
