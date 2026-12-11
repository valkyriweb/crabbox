# syntax=docker/dockerfile:1
# Use the same Ubuntu base as the default Crabbox local-container image.
FROM docker.io/library/ubuntu@sha256:2260313b31c8c011cd2eebe728008efac1b3982be73eb71348ea2648d2c0e09b

ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 \
    && apt-get update \
    && DEBIAN_FRONTEND=noninteractive apt-get install --yes --no-install-recommends \
      ca-certificates curl git openssh-server rsync sudo python3 ripgrep \
    && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_*

WORKDIR /opt/crabbox/pi-autoresearch
COPY package.json package-lock.json ./
RUN curl --fail --silent --show-error --location --retry 3 \
      -o /tmp/node.tgz https://nodejs.org/dist/v24.22.2/node-v24.22.2-linux-x64.tar.gz \
    && echo '361718c444e49af2ca5a110c83ba6a8901143f23ab285ebbef0341f391f482a9  /tmp/node.tgz' | sha256sum -c - \
    && mkdir node \
    && tar xzf /tmp/node.tgz -C node --strip-components=1 \
    && rm /tmp/node.tgz \
    && PATH="$PWD/node/bin:$PATH" npm ci --omit=dev --ignore-scripts --no-audit --no-fund \
    && rm -rf /root/.npm

COPY --chmod=0755 pi-autoresearch /usr/local/bin/pi-autoresearch
WORKDIR /
