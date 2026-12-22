cd /home/user/wt/trusted-header-sign-in
python3 /tmp/claude-0/s/555654994712/scratchpad/mut.py /tmp/claude-0/s/555654994712/scratchpad/m3h.json; git status --short
golangci-lint run --allow-parallel-runners --timeout 30m -j 2 ./internal/proxytest ./internal/headerauth ./internal/signinsvc ./internal/errcode ./internal/store/codec ./pkg/principal ./pkg/session/... ./pkg/backup ./pkg/store/... ./internal/api/server ./pkg/dustpan ./internal/store/sqlite ./internal/store/postgres 2>&1; echo lint exit $?
