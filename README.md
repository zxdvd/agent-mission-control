# Personal Mission Control

Personal Mission Control (PMC) helps a person and their agents keep track of ongoing responsibilities, delivered artifacts, verification evidence and the next action. An agent can record an artifact even when it started the work outside PMC.

The v3 implementation starts with a self-hosted Go HTTP server, a local SQLite database and a standalone HTTP CLI. The server owns durable state. A workstation or an external agent can use the CLI against the same server. Source-control observation and agent execution are optional capabilities.

Development follows the v1.3 design, beginning with delivery tracking and the CLI. The web interface is a separate development stream.
