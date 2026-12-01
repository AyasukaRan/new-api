ARG TUNNEL_BASE_IMAGE
FROM ${TUNNEL_BASE_IMAGE}
RUN apk add --no-cache openssh-client
ENTRYPOINT ["ssh"]
