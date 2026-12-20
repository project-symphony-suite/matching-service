FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/matching-service ./cmd/matching-service

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/matching-service /matching-service
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/matching-service"]
