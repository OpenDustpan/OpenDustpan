FROM scratch
ENV PATH=/usr/local/bin
COPY dustpan-launcher /dustpan-launcher
COPY step-helper /usr/local/bin/tofu
# The test image checks the launcher as PID 1 of a container. The launcher makes
# its namespaces at start, and this needs the root user of the container. The
# image holds only the test binaries and is never pushed or run outside of the test.
# nosemgrep: dockerfile.security.missing-user-entrypoint.missing-user-entrypoint
ENTRYPOINT ["/dustpan-launcher"]
