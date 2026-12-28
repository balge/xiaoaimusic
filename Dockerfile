FROM mwader/static-ffmpeg:7.1.1@sha256:11a44711684c0b9f754c047dcd64235b8b52deab251bd0e0a86f22faa160749c AS media
FROM node:22-bookworm-slim@sha256:c88745c2d38bc82ba20d2bdfdb18423b1d2b8968dbcfc6dbae140044ed14b31e
RUN apt-get -o Acquire::Retries=1 update && apt-get install -y --no-install-recommends pulseaudio-utils && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=media /ffmpeg /usr/local/bin/ffmpeg
RUN mkdir -p /etc/ssl/certs /data /keys && node -e 'console.log(require("tls").rootCertificates.join("\n"))' > /etc/ssl/certs/ca-certificates.crt && chown node:node /data /keys
COPY node_modules ./node_modules
COPY runner.js package.json ./
COPY .work/xiaoaimusic /app/xiaoaimusic
ENV DATA=/data KEYS=/keys
USER node
VOLUME ["/data","/keys"]
EXPOSE 18765
HEALTHCHECK --interval=30s --timeout=5s --start-period=8s CMD ["/app/xiaoaimusic","health"]
ENTRYPOINT ["/app/xiaoaimusic"]
