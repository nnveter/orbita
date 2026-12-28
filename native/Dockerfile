FROM python:3.13-alpine@sha256:2dafa4c95926379dcc636436837cce19e084c7c42cf65f141e011529febca06e
RUN mkdir /data && chown 10001:10001 /data && test -s /etc/ssl/certs/ca-certificates.crt
COPY --chmod=755 bin/cluster /usr/local/bin/cluster
COPY bin/cluster.exe bin/cluster-linux-arm64 bin/cluster-darwin-arm64 bin/cluster-darwin-amd64 bin/cluster-android-arm64 bin/orbita.ap[k] bin/agents.si[g] /opt/orbita/
COPY examples/stats.py examples/docker.json /opt/orbita/
WORKDIR /data
ENV ORBITA_WORK_DIR=/data
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/cluster"]
CMD ["worker", "-profiles", "/opt/orbita/docker.json"]
