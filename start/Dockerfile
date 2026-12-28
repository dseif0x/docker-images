# start: a start page of links with three meters (see main.go).
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod main.go main_test.go page.html ./
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /start .

FROM scratch
COPY --from=build /start /start
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/start"]
