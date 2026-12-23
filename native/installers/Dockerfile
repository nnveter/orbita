FROM python:3.13-alpine
RUN mkdir /data && chown 10001:10001 /data
COPY cluster /usr/local/bin/cluster
COPY stats.py docker.json /opt/orbita/
WORKDIR /data
ENV ORBITA_WORK_DIR=/data
USER 10001:10001
ENTRYPOINT ["/usr/local/bin/cluster"]
