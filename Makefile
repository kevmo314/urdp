WIN_ENV = CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32-gcc CXX=x86_64-w64-mingw32-g++ \
	PKG_CONFIG_LIBDIR=$(CURDIR)/third_party/windows/lib/pkgconfig

.PHONY: all linux linux-release windows windows-deps test vet vet-windows clean

all: linux

linux:
	go build -o bin/urdp .

# Also compiles the static-runtime MF source DLL before go:embed is evaluated.
windows-deps:
	scripts/build-windows-deps.sh

# Windows links a minimal static FFmpeg for hardware encoding (tag libav).
windows: windows-deps
	@# Go does not track changes to the static FFmpeg archives in its build cache.
	$(WIN_ENV) go build -a -tags libav -ldflags "-s -w" -o bin/urdp.exe .

test:
	go test -race ./...

vet:
	go vet ./...

vet-windows: windows-deps
	$(WIN_ENV) go vet -tags libav ./...

clean:
	rm -rf bin

# Build the codec archives for macOS 13: current Homebrew bottles can have a
# newer deployment target, even when the final Go link requests macOS 13.
MAC_DEPS = $(CURDIR)/third_party/darwin
MAC_X264_REV = b35605ace3ddf7c1a5d67a2eb553f034aef41d55
MAC_OPUS_VERSION = 1.6.1
MAC_ENV = MACOSX_DEPLOYMENT_TARGET=13.0 CFLAGS="-O3 -mmacosx-version-min=13.0"

.PHONY: mac mac-deps
mac-deps: $(MAC_DEPS)/lib/libx264.a $(MAC_DEPS)/lib/libopus.a

$(MAC_DEPS)/lib/libx264.a:
	@mkdir -p $(MAC_DEPS)/src
	curl -fL https://code.videolan.org/videolan/x264/-/archive/$(MAC_X264_REV)/x264-$(MAC_X264_REV).tar.gz -o $(MAC_DEPS)/src/x264.tar.gz
	rm -rf $(MAC_DEPS)/src/x264-$(MAC_X264_REV)
	tar -xzf $(MAC_DEPS)/src/x264.tar.gz -C $(MAC_DEPS)/src
	cd $(MAC_DEPS)/src/x264-$(MAC_X264_REV) && $(MAC_ENV) ./configure --prefix=$(MAC_DEPS) --enable-static --disable-shared --disable-cli --disable-opencl
	MACOSX_DEPLOYMENT_TARGET=13.0 $(MAKE) -C $(MAC_DEPS)/src/x264-$(MAC_X264_REV) -j$$(sysctl -n hw.logicalcpu)
	MACOSX_DEPLOYMENT_TARGET=13.0 $(MAKE) -C $(MAC_DEPS)/src/x264-$(MAC_X264_REV) install

$(MAC_DEPS)/lib/libopus.a:
	@mkdir -p $(MAC_DEPS)/src
	curl -fL https://ftp.osuosl.org/pub/xiph/releases/opus/opus-$(MAC_OPUS_VERSION).tar.gz -o $(MAC_DEPS)/src/opus.tar.gz
	@echo "6ffcb593207be92584df15b32466ed64bbec99109f007c82205f0194572411a1  $(MAC_DEPS)/src/opus.tar.gz" | shasum -a 256 -c -
	rm -rf $(MAC_DEPS)/src/opus-$(MAC_OPUS_VERSION)
	tar -xzf $(MAC_DEPS)/src/opus.tar.gz -C $(MAC_DEPS)/src
	cd $(MAC_DEPS)/src/opus-$(MAC_OPUS_VERSION) && $(MAC_ENV) ./configure --prefix=$(MAC_DEPS) --enable-static --disable-shared --disable-extra-programs --disable-doc
	MACOSX_DEPLOYMENT_TARGET=13.0 $(MAKE) -C $(MAC_DEPS)/src/opus-$(MAC_OPUS_VERSION) -j$$(sysctl -n hw.logicalcpu)
	MACOSX_DEPLOYMENT_TARGET=13.0 $(MAKE) -C $(MAC_DEPS)/src/opus-$(MAC_OPUS_VERSION) install

# The "urdp Microphone" CoreAudio driver, embedded into bin/urdp and
# installed with `sudo urdp -install-audio-driver`. Ad-hoc signed.
MAC_DRIVER_SRC = internal/vdev/macdriver/src
MAC_DRIVER = internal/vdev/macdriver/build/urdp-audio.driver

.PHONY: mac-driver
mac-driver:
	rm -rf $(MAC_DRIVER)
	mkdir -p $(MAC_DRIVER)/Contents/MacOS
	cp $(MAC_DRIVER_SRC)/Info.plist $(MAC_DRIVER)/Contents/
	clang -O2 -Wall -Werror -bundle -arch arm64 -arch x86_64 -mmacosx-version-min=13.0 \
		-framework CoreAudio -framework CoreFoundation \
		-o $(MAC_DRIVER)/Contents/MacOS/urdp_audio $(MAC_DRIVER_SRC)/urdp_audio.c
	codesign --force --sign - --timestamp=none $(MAC_DRIVER)

.PHONY: mac-driver-test
mac-driver-test:
	@mkdir -p bin
	clang -O1 -g -Wall -Werror -fsanitize=address,undefined -framework CoreAudio -framework CoreFoundation \
		-o bin/urdp_audio_test $(MAC_DRIVER_SRC)/urdp_audio_test.c
	bin/urdp_audio_test

# --static alone emits -lfoo, which prefers a dylib if one exists. Replace
# those flags with archive paths, and rebuild cgo to avoid cached dynamic flags.
mac: mac-deps mac-driver
	@mkdir -p bin
	@printf '%s\n' '#!/bin/sh' 'set -e' 'flags=$$(pkg-config --static "$$@")' 'printf "%s\n" "$$flags" | sed "s|-lx264|$(MAC_DEPS)/lib/libx264.a|g; s|-lopus|$(MAC_DEPS)/lib/libopus.a|g"' > bin/pkg-config-darwin
	@chmod +x bin/pkg-config-darwin
	MACOSX_DEPLOYMENT_TARGET=13.0 CGO_ENABLED=1 CGO_CFLAGS="-O2 -g -mmacosx-version-min=13.0" PKG_CONFIG_LIBDIR="$(MAC_DEPS)/lib/pkgconfig" PKG_CONFIG_PATH="$(MAC_DEPS)/lib/pkgconfig" PKG_CONFIG="$(CURDIR)/bin/pkg-config-darwin" go build -a -ldflags "-s -w" -o bin/urdp .

# Release build for Linux: codecs linked statically so the binary only
# needs the X11 and PulseAudio libraries every desktop already has. Distro
# packages don't ship a static x264, so it's built from source.
LINUX_DEPS = $(CURDIR)/third_party/linux
LINUX_STATIC_LIBS = x264 opus vpx aom Xpresent

$(LINUX_DEPS)/lib/libx264.a:
	@mkdir -p $(LINUX_DEPS)/src
	[ -d $(LINUX_DEPS)/src/x264 ] || git clone --depth 1 --branch stable https://code.videolan.org/videolan/x264.git $(LINUX_DEPS)/src/x264
	cd $(LINUX_DEPS)/src/x264 && ./configure --prefix=$(LINUX_DEPS) --enable-static --enable-pic --disable-cli
	$(MAKE) -C $(LINUX_DEPS)/src/x264 -j$$(nproc) install

$(LINUX_DEPS)/lib/libavcodec.a: scripts/build-linux-nvenc.sh
	$< "$(LINUX_DEPS)"

# The Vulkan capture layer; see hooks/README.md.
.PHONY: vulkan-layer
vulkan-layer:
	@mkdir -p bin/vulkan
	$(CXX) -O2 -std=c++17 -fPIC -shared -fvisibility=hidden -pthread -static-libstdc++ -static-libgcc \
		hooks/vulkan/layer.cpp -o bin/vulkan/liburdp-vk.so
	cp hooks/vulkan/urdp.json bin/vulkan/

linux-release: $(LINUX_DEPS)/lib/libx264.a $(LINUX_DEPS)/lib/libavcodec.a
	@mkdir -p bin
	@# Only the codecs are made static (with their private deps); --static on
	@# everything would also hard-link libpulse's versioned private library.
	@printf '%s\n' '#!/bin/sh' 'set -e' 'flags=$$(pkg-config "$$@")' \
		'for l in $(LINUX_STATIC_LIBS); do' \
		'  case " $$flags " in *" -l$$l "*) ;; *) continue;; esac' \
		'  p=$$(echo $$l | tr A-Z a-z)' \
		'  a=$$(pkg-config --variable=libdir $$p)/lib$$l.a' \
		'  [ -f "$$a" ] || a=$$($${CC:-cc} -print-file-name=lib$$l.a)' \
		'  [ -f "$$a" ] || continue' \
		'  priv=$$(pkg-config --static --libs-only-l $$p | sed "s|-l$$l\\b||")' \
		'  flags=$$(printf "%s" "$$flags" | sed "s|-l$$l\\b|$$a $$priv|")' \
		'done' \
		'printf "%s\n" "$$flags"' > bin/pkg-config-static
	@chmod +x bin/pkg-config-static
	PKG_CONFIG_PATH=$(LINUX_DEPS)/lib/pkgconfig PKG_CONFIG=$(CURDIR)/bin/pkg-config-static go build -tags libav,nvgl -a -ldflags "-s -w" -o bin/urdp .
	@! readelf -d bin/urdp | grep NEEDED | grep -E 'libx264|libopus|libvpx|libaom|libva|libavcodec|libavutil|libcuda|libnvidia-encode|libGL|libXpresent'
