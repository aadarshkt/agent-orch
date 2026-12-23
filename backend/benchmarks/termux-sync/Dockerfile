# The termux-sync runtime: the agent image plus this repo's one runtime
# dependency, rich. PYTHONPATH points at the checkout, so a replay tests the
# commit it checked out, not an installed copy.
#   docker build -t agent-orch-termux-sync:latest backend/benchmarks/termux-sync
FROM agent-orch-commandcode:latest
RUN pip install --no-cache-dir "rich>=13.0.0"
