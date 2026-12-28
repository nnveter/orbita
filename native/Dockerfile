FROM python:3.14-alpine@sha256:9d944bbbe74e157fd2489f44c5217fdf29c5edde90a11f1a99626570ae0ce193
RUN mkdir /data && chown 10001:10001 /data && test -s /etc/ssl/certs/ca-certificates.crt
COPY --chmod=755 bin/cluster /usr/local/bin/cluster
COPY bin/cluster.exe bin/cluster-linux-arm64 bin/cluster-darwin-arm64 bin/cluster-darwin-amd64 bin/cluster-android-arm64 bin/orbita.ap[k] bin/agents.si[g] /opt/orbita/
COPY examples/stats.py examples/docker.json /opt/orbita/
WORKDIR /data
ENV ORBITA_WORK_DIR=/data
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/cluster"]
CMD ["worker", "-profiles", "/opt/orbita/docker.json"]
