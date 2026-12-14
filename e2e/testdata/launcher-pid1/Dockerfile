FROM scratch
ENV PATH=/usr/local/bin
COPY dustpan-launcher /dustpan-launcher
COPY step-helper /usr/local/bin/tofu
USER 65532:65532
ENTRYPOINT ["/dustpan-launcher"]
