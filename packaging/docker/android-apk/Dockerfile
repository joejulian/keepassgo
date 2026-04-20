FROM golang:1.26-bookworm AS gobase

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
