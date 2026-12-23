FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS gobase

FROM eclipse-temurin:25-jdk

RUN apt-get update && apt-get install -y --no-install-recommends \
    findutils \
    git \
    make \
 && rm -rf /var/lib/apt/lists/*

COPY --from=gobase /usr/local/go /usr/local/go

ENV JAVA_HOME=/opt/java/openjdk
ENV PATH=/usr/local/go/bin:${PATH}

WORKDIR /workspace
