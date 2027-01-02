# A Docker server of its own with Go inside, for run.sh.
ARG GO_VERSION
ARG DIND
FROM golang:${GO_VERSION}-alpine AS go
FROM docker:${DIND}
RUN apk add --no-cache bash curl git grep tar && adduser -D -G docker tester
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false
