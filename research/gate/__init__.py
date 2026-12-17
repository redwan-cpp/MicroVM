"""The release gate: a local security review of a billing update.

A candidate script runs in a fresh microVM through the sandbox's MCP
server; rules on the host turn what was observed into a decision
(ELIGIBLE, BLOCK or REVIEW). Standard library only, Python 3.9 or newer
(docs/adr/0012-release-gate-driver-in-python.md). This is an unaudited
teaching system: it shows specific behavior during one run and cannot
certify a program as safe.
"""
