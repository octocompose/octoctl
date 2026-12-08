# Local docs server.

# Serve the user docs (../docs) with leafwiki, auth disabled for local dev.
leafwiki:
    leafwiki --data-dir="docs" --jwt-secret="none" --admin-password="insecure" --allow-insecure --disable-auth

fix-docs:
    prettier --write .
    cd docs; prettier --write .
