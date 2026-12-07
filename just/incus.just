# Incus CLI passthrough.

# Run commands on the configured Incus remote: just incus list
[doc("Run incus CLI commands against INCUS_REMOTE (default: local)")]
incus *args:
    @echo "Using remote '${INCUS_REMOTE-"local"}': incus $*" >&2
    @incus "$@"
