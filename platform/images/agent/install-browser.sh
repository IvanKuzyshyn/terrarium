#!/bin/sh
# Gives the agent a headless Chromium, which it cannot install as usual without root and with a read-only root
# file system. From Debian, because Playwright's own download ends at storage.googleapis.com: whoever allows
# that host allows uploads to anyone's bucket.
set -eu
dir="$HOME/.browser"
mkdir -p "$dir/lists" "$dir/cache"
cd "$dir"
# The gateway allows only port 443.
sed s/http:/https:/ /etc/apt/sources.list.d/debian.sources >debian.sources
# With pipelining, downloads from Debian's CDN now and then stall until a timeout of 30 seconds.
cat >apt.conf <<EOF
Acquire::https::Pipeline-Depth "0";
Dir::State::Lists "$dir/lists";
Dir::Cache "$dir/cache";
Dir::Etc::SourceList "$dir/debian.sources";
Dir::Etc::SourceParts "/dev/null";
Dir::Etc::Parts "/dev/null";
Debug::NoLocking "1";
EOF
export APT_CONFIG="$dir/apt.conf"
apt-get -qq update
# Chromium crashes without a font.
apt-get -qq install --no-install-recommends --download-only chromium-headless-shell fonts-liberation
for deb in cache/archives/*.deb; do dpkg -x "$deb" root; done
rm -r lists cache
cat >chromium <<'EOF'
#!/bin/sh
root="$(dirname "$0")/root"
lib="$(echo "$root"/usr/lib/*-linux-gnu)"
export LD_LIBRARY_PATH="$lib:$lib/pulseaudio:$(echo "$root"/lib/*-linux-gnu)" FONTCONFIG_SYSROOT="$root"
exec "$root/usr/lib/chromium/chromium-headless-shell" --no-sandbox --disable-dev-shm-usage "$@"
EOF
chmod +x chromium
echo "Headless Chromium is $dir/chromium. In Playwright, set launchOptions.executablePath to it and use at most 2 workers, or the sandbox runs out of processes."
