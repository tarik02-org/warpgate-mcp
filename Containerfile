FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/warpgate-mcp /warpgate-mcp
EXPOSE 8080
ENTRYPOINT ["/warpgate-mcp"]
