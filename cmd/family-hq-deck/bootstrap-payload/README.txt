The release builder embeds manifest.json, manifest.sig and release.tar.gz here
in a temporary build directory. Normal developer builds have no bundled
release and require explicit URLs and a locally trusted public key.
