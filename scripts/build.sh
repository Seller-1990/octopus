#!/bin/bash

# Exit on any error, but handle errors gracefully
set -e

# Enable error trapping
trap 'handle_error $? $LINENO' ERR

# =============================================================================
# Configuration
# =============================================================================

# Project configuration
readonly APP_NAME="octopus"
readonly MAIN_DIR="./"
readonly ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly OUTPUT_DIR="build"

resolve_git_version() {
    local exact_tag
    if exact_tag="$(git describe --tags --exact-match 2>/dev/null)"; then
        printf '%s' "${exact_tag}"
        return
    fi
    # Dev 构建:基于最近 tag 的 patch 位 +1 派生,避免硬编码 fallback 落后于实际版本。
    local last_tag next_version
    if last_tag="$(git describe --tags --abbrev=0 2>/dev/null)" \
        && [[ "${last_tag}" =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)$ ]]; then
        next_version="v${BASH_REMATCH[1]}.${BASH_REMATCH[2]}.$((BASH_REMATCH[3] + 1))"
        printf '%s-dev+%s' "${next_version}" "$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown')"
    else
        printf 'dev+%s' "$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown')"
    fi
}

# Build metadata
readonly BUILD_TIME="$(TZ='Asia/Shanghai' date +'%F %T %z')"
readonly GIT_AUTHOR="Seller-1990"
readonly GIT_VERSION="$(resolve_git_version)"
readonly COMMIT_ID="$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown')"

# Build flags
readonly LDFLAGS="-X 'github.com/bestruirui/octopus/internal/conf.Version=${GIT_VERSION}' \
                  -X 'github.com/bestruirui/octopus/internal/conf.BuildTime=${BUILD_TIME}' \
                  -X 'github.com/bestruirui/octopus/internal/conf.Author=${GIT_AUTHOR}' \
                  -X 'github.com/bestruirui/octopus/internal/conf.Commit=${COMMIT_ID}' \
                  -s -w"

# =============================================================================
# Utility Functions
# =============================================================================

log_info() {
    echo "ℹ️  $1"
}

log_success() {
    echo "✅ $1"
}

log_error() {
    echo "❌ $1" >&2
}

log_warning() {
    echo "⚠️  $1" >&2
}

log_step() {
    echo ""
    echo "🔧 $1"
    echo "────────────────────────────────────────"
}

archive_metadata() {
    local basename_file="$1"
    local archive_entry="${APP_NAME}"
    local archive_file="${basename_file}.zip"

    if [[ "$basename_file" == "${APP_NAME}-desktop-"*.exe ]]; then
        archive_entry="${APP_NAME}-desktop.exe"
        archive_file="${basename_file%.exe}.zip"
    elif [[ "$basename_file" == "${APP_NAME}-windows-"*.exe || "$basename_file" == *.exe ]]; then
        archive_entry="${APP_NAME}.exe"
        archive_file="${basename_file%.exe}.zip"
    fi

    printf '%s\t%s\n' "${archive_file}" "${archive_entry}"
}

# Error handling function
handle_error() {
    local exit_code=$1
    local line_number=$2
    log_error "Build failed at line ${line_number} with exit code ${exit_code}"
    log_error "Command that failed: $(sed -n "${line_number}p" "$0" | xargs)"
    log_error "Check the output above for more details"
    exit $exit_code
}

# =============================================================================
# Setup Functions
# =============================================================================
command_exists() {
    command -v "$1" >/dev/null 2>&1
}

prepare_environment() {
    log_step "Preparing build environment"

    # Check and install required commands
    log_info "Checking required commands..."

    # Check Go
    if ! command_exists go; then
        log_error "Go is not installed. Please install Go from https://golang.org/dl/"
        return 1
    fi

    local go_version=$(go version 2>/dev/null | grep -o 'go[0-9]\+\.[0-9]\+' | head -1)
    log_success "Go version: $go_version"

    # Check Python
    if ! command_exists python3; then
        log_error "Python is not installed. Please install Python from https://www.python.org/downloads/"
        return 1
    fi

    local python_version=$(python3 --version 2>/dev/null)
    log_success "Python version: $python_version"

    # Check Node.js
    if ! command_exists node; then
        log_error "Node.js is not installed. Please install Node.js from https://nodejs.org/"
        return 1
    fi

    local node_version=$(node --version 2>/dev/null)
    log_success "Node.js version: $node_version"

    # Check pnpm
    if ! command_exists pnpm; then
        log_error "pnpm is not installed. Please install pnpm: npm install -g pnpm"
        return 1
    fi

    local pnpm_version=$(pnpm --version 2>/dev/null)
    log_success "pnpm version: $pnpm_version"

    # Check git
    if ! command_exists git; then
        log_error "git is not installed."
        return 1
    fi

    # Check curl
    if ! command_exists curl; then
        log_error "curl is not installed."
        return 1
    fi

    # Check unzip
    if ! command_exists unzip; then
        log_error "unzip is not installed."
        return 1
    fi

    # Check tar
    if ! command_exists tar; then
        log_error "tar is not installed."
        return 1
    fi

    # Check zip
    if ! command_exists zip; then
        log_error "zip is not installed."
        return 1
    fi

    # Check md5sum (or md5 on macOS)
    if ! command_exists md5sum && ! command_exists md5; then
        log_error "md5sum or md5 is not installed."
        return 1
    fi

    log_success "All required commands installed"

    # Create output directory and subdirectories
    log_info "Creating output directory structure: ${OUTPUT_DIR}"

    # Check if OUTPUT_DIR exists (including symlinks)
    if [ -e "${OUTPUT_DIR}" ]; then
        if [ -d "${OUTPUT_DIR}" ]; then
            log_success "Output directory already exists: ${OUTPUT_DIR}"
        else
            log_error "Output path exists but is not a directory: ${OUTPUT_DIR}"
            log_error "Path type: $(ls -la "${OUTPUT_DIR}" 2>/dev/null || echo 'Cannot determine type')"
            return 1
        fi
    else
        # Try to create the directory
        if ! mkdir -p "${OUTPUT_DIR}"; then
            log_error "Failed to create output directory: ${OUTPUT_DIR}"
            log_error "Current working directory: $(pwd)"
            log_error "Directory permissions: $(ls -la . 2>/dev/null || echo 'Cannot list directory')"
            return 1
        fi
        log_success "Created output directory: ${OUTPUT_DIR}"
    fi

    # Create subdirectories for organized output
    local subdirs=("bin" "docker" "archives")
    for subdir in "${subdirs[@]}"; do
        if ! mkdir -p "${OUTPUT_DIR}/${subdir}"; then
            log_error "Failed to create subdirectory: ${OUTPUT_DIR}/${subdir}"
            return 1
        fi
    done
    log_success "Created output subdirectories: bin, docker, archives"

    log_info "Tidying Go modules..."
    if ! go mod tidy -diff >/dev/null 2>&1; then
        log_error "Failed to tidy Go modules"
        return 1
    fi

    log_success "Build environment ready"
}

# Clean-tree guard: 未提交/未跟踪的代码混进构建产物是事故模式
# （2026-09-04 NAS 生产镜像混入未完成的 WIP 掩码功能），发布构建必须在
# 干净树上进行。在 go mod tidy 与 update_price 生成之后、go build 之前检查，
# 确保生成步骤没有弄脏工作树。SKIP_CLEAN_TREE_CHECK=1 可显式跳过（仅限本地调试构建）。
check_clean_tree() {
    if [ "${SKIP_CLEAN_TREE_CHECK:-0}" != "1" ]; then
        local dirty
        # 与 Go 工具链标记 vcs.modified 的判定保持一致（go 内部执行无路径过滤的 git status --porcelain），
        # 否则根目录未忽略的未跟踪文件会让这里误判干净、产物却带 vcs.modified=true。
        dirty="$(git -C "${ROOT_DIR}" status --porcelain 2>/dev/null || true)"
        if [ -n "${dirty}" ]; then
            log_error "Working tree has uncommitted or untracked non-ignored files; refusing to build."
            log_error "Commit/stash them or clean non-ignored untracked files first; set SKIP_CLEAN_TREE_CHECK=1 for local debug builds."
            log_error "Dirty paths: $(echo "${dirty}" | head -5 | tr '\n' ' ')"
            return 1
        fi
        log_success "Working tree is clean"
    else
        log_warning "Skipping clean-tree check (SKIP_CLEAN_TREE_CHECK=1)"
    fi
}

# =============================================================================
# Build Functions
# =============================================================================

build_frontend() {
    log_step "Building frontend"

    local web_dir="web"

    # Check if web directory exists
    if [ ! -d "$web_dir" ]; then
        log_error "Web directory not found: $web_dir"
        log_error "Please run this script from the project root directory"
        return 1
    fi

    # Change to web directory
    cd "$web_dir" || return 1

    # Install dependencies
    log_info "Installing frontend dependencies..."
    if ! pnpm install --frozen-lockfile; then
        log_error "Failed to install frontend dependencies"
        cd ..
        return 1
    fi
    log_success "Frontend dependencies installed"

    # Build the project
    log_info "Building frontend project..."
    if ! NEXT_PUBLIC_APP_VERSION="$GIT_VERSION" pnpm run build; then
        log_error "Failed to build frontend project"
        cd ..
        return 1
    fi
    log_success "Frontend build completed"

    # Return to original directory
    cd ..

    # Move out directory to static directory
    log_info "Moving frontend output to static directory..."
    
    # Remove old static/out if exists
    if [ -d "static/out" ]; then
        rm -rf "static/out"
        log_info "Removed old static/out directory"
    fi
    
    # Move web/out to static/out
    if [ -d "${web_dir}/out" ]; then
        mv "${web_dir}/out" "static/"
        log_success "Moved frontend output to static/out"
    else
        log_error "Frontend output directory not found: ${web_dir}/out"
        return 1
    fi

    return 0
}

update_price() {
    log_step "Updating price"
    if ! python3 scripts/updatePrice.py; then
        log_error "Failed to update price"
        return 1
    fi
    log_success "Price updated"
}


get_go_arch() {
    case "$1" in
    "x86_64") echo "amd64" ;;
    "arm64") echo "arm64" ;;
    "x86") echo "386" ;;
    "armv7") echo "arm" ;;
    *)
        log_error "Unsupported architecture: $1"
        return 1
        ;;
    esac
}

build_standard() {
    local os="$1"
    local arch="$2"
    local go_arch

    if ! go_arch="$(get_go_arch "${arch}")"; then
        log_error "Failed to get Go architecture: ${arch}"
        return 1
    fi

    local output_file="${OUTPUT_DIR}/bin/${APP_NAME}-${os}-${arch}"

    log_info "Building ${os}/${arch}..."

    if ! GOOS="${os}" GOARCH="${go_arch}" CGO_ENABLED=0 \
        go build -o "${output_file}" -ldflags="${LDFLAGS}" -tags=jsoniter "${MAIN_DIR}" 2>&1; then
        log_error "Failed to build ${os}/${arch}"
        log_error "Build command: GOOS=${os} GOARCH=${go_arch} CGO_ENABLED=0 go build -o ${output_file} -ldflags=\"${LDFLAGS}\" -tags=jsoniter ${MAIN_DIR}"
        return 1
    fi

    if [ ! -f "${output_file}" ]; then
        log_error "Build completed but output file not found: ${output_file}"
        return 1
    fi

    log_success "Built ${os}/${arch} → bin/$(basename "${output_file}")"
}

# build_desktop 构建 Windows 桌面版：GUI 子系统（无终端窗口），
# 内置 desktop 子命令（用户数据目录、文件日志、托盘、自动打开浏览器）。
build_desktop() {
    local arch="${1:-x86_64}"
    local go_arch

    if ! go_arch="$(get_go_arch "${arch}")"; then
        return 1
    fi

    local output_file="${OUTPUT_DIR}/bin/${APP_NAME}-desktop-${arch}.exe"
    local desktop_ldflags="${LDFLAGS} -H windowsgui"

    log_info "Building desktop ${arch} (GUI, no console)..."

    if ! GOOS="windows" GOARCH="${go_arch}" CGO_ENABLED=0 \
        go build -o "${output_file}" -ldflags="${desktop_ldflags}" -tags=jsoniter "${MAIN_DIR}" 2>&1; then
        log_error "Failed to build desktop ${arch}"
        log_error "Build command: GOOS=windows GOARCH=${go_arch} CGO_ENABLED=0 go build -o ${output_file} -ldflags=\"${desktop_ldflags}\" -tags=jsoniter ${MAIN_DIR}"
        return 1
    fi

    if [ ! -f "${output_file}" ]; then
        log_error "Build completed but output file not found: ${output_file}"
        return 1
    fi

    log_success "Built desktop ${arch} → bin/$(basename "${output_file}")"
}

# package_installer 用 NSIS 生成 Windows 安装包（需要 makensis）。
# 用法: package_installer <desktop-exe> [arch]
package_installer() {
    local desktop_bin="${1:-${OUTPUT_DIR}/bin/${APP_NAME}-desktop-x86_64.exe}"
    local arch="${2:-x86_64}"

    if ! command_exists makensis; then
        log_error "makensis not found. Install NSIS first: brew install nsis (macOS) or https://nsis.sourceforge.io/"
        return 1
    fi

    if [ ! -f "${desktop_bin}" ]; then
        log_error "Desktop binary not found: ${desktop_bin}"
        return 1
    fi

    local installer_dir="${OUTPUT_DIR}/installer"
    local version="${GIT_VERSION}"

    log_step "Packaging Windows installer (NSIS)"

    # NSIS 3.12 在含空格的当前工作目录下 File 指令解析异常（已知 bug），
    # 因此用无空格的临时目录作为构建工作目录。
    local work_dir
    if ! work_dir="$(mktemp -d "${TMPDIR:-/tmp}/octopus-nsis-XXXXXX")"; then
        log_error "Failed to create temp work dir"
        return 1
    fi

    mkdir -p "${installer_dir}"
    if ! cp "${desktop_bin}" "${work_dir}/octopus-desktop.exe" || ! cp LICENSE "${work_dir}/LICENSE"; then
        log_error "Failed to prepare installer inputs"
        rm -rf "${work_dir}"
        return 1
    fi

    if ! (cd "${work_dir}" && makensis \
        -DVERSION="${version}" \
        "-DBIN_PATH=${work_dir}/octopus-desktop.exe" \
        "-DLICENSE_PATH=${work_dir}/LICENSE" \
        "-DOUT_PATH=${work_dir}/octopus-setup-${version}.exe" \
        "${ROOT_DIR}/scripts/installer/windows/octopus.nsi"); then
        log_error "Failed to run makensis"
        rm -rf "${work_dir}"
        return 1
    fi

    local installer_file="${installer_dir}/octopus-setup-${version}-${arch}.exe"
    if [ -f "${work_dir}/octopus-setup-${version}.exe" ]; then
        mv "${work_dir}/octopus-setup-${version}.exe" "${installer_file}"
        rm -rf "${work_dir}"
        log_success "Installer ready: ${installer_file}"
    else
        log_error "makensis finished but installer not found"
        rm -rf "${work_dir}"
        return 1
    fi
}

# =============================================================================
# Packaging Functions
# =============================================================================

package_nfpm() {
    log_step "Packaging deb/rpm with nfpm"

    if ! command_exists nfpm; then
        log_warning "nfpm not found, skipping deb/rpm packaging"
        log_info "Install: go install github.com/goreleaser/nfpm/v2/cmd/nfpm@latest"
        return 0
    fi

    local pkg_dir="${OUTPUT_DIR}/packages"
    mkdir -p "${pkg_dir}"

    local version="${GIT_VERSION#v}"  # strip leading 'v' for package version

    local archs=("x86_64:amd64" "arm64:arm64" "armv7:armhf" "x86:i386")

    for entry in "${archs[@]}"; do
        local build_arch="${entry%%:*}"
        local pkg_arch="${entry#*:}"
        local binary="${OUTPUT_DIR}/bin/${APP_NAME}-linux-${build_arch}"

        if [ ! -f "${binary}" ]; then
            log_warning "Binary not found for ${build_arch}, skipping package"
            continue
        fi

        # Prepare staging area
        local staging
        staging="$(mktemp -d "${TMPDIR:-/tmp}/octopus-nfpm-XXXXXX")"
        cp "${binary}" "${staging}/octopus"
        chmod 755 "${staging}/octopus"
        cp "${ROOT_DIR}/scripts/packaging/octopus.service" "${staging}/octopus.service"

        # Generate packages
        for fmt in deb rpm; do
            log_info "Creating ${fmt} for ${pkg_arch}..."
            if VERSION="${version}" ARCH="${pkg_arch}" nfpm package \
                --config "${ROOT_DIR}/scripts/packaging/nfpm.yaml" \
                --packager "${fmt}" \
                --target "${pkg_dir}/" 2>&1; then
                log_success "Created ${fmt} package for ${pkg_arch}"
            else
                log_warning "Failed to create ${fmt} for ${pkg_arch}"
            fi
        done

        rm -rf "${staging}"
    done

    local pkg_count
    pkg_count=$(find "${pkg_dir}" -type f \( -name "*.deb" -o -name "*.rpm" \) | wc -l | tr -d ' ')
    log_success "Created ${pkg_count} packages in ${pkg_dir}/"
}

# =============================================================================
# Post-build Functions
# =============================================================================

create_archives() {
    log_step "Creating distribution archives"

    local archives_dir="${OUTPUT_DIR}/archives"

    if ! cp README.md LICENSE "${archives_dir}/"; then
        log_error "Failed to copy archive documentation"
        return 1
    fi

    local archive_count=0
    local failed=0

    # Archive only macOS binaries (Linux uses raw binary + deb/rpm; Windows uses NSIS installer)
    while IFS= read -r -d '' file; do
        local basename_file
        basename_file=$(basename "$file")

        # Skip platforms that have dedicated package formats
        case "${basename_file}" in
            *-linux-*|*-windows-*|*-desktop-*) continue ;;
        esac

        local archive_file archive_entry
        IFS=$'\t' read -r archive_file archive_entry < <(archive_metadata "${basename_file}")

        if ! cp "$file" "${archives_dir}/${archive_entry}" 2>/dev/null; then
            log_error "Failed to copy $file to ${archives_dir}/${archive_entry}"
            failed=1
            continue
        fi

        if (cd "${archives_dir}" && zip -q "${archive_file}" "${archive_entry}" README.md LICENSE 2>/dev/null); then
            rm -f "${archives_dir}/${archive_entry}"
            archive_count=$((archive_count + 1))
            log_success "Archived: archives/${archive_file}"
        else
            log_error "Failed to create archive: ${archive_file}"
            rm -f "${archives_dir}/${archive_entry}"
            failed=1
        fi
    done < <(find "${OUTPUT_DIR}/bin/" -name "${APP_NAME}-*" -type f -print0 2>/dev/null)

    # Cleanup documentation files from archives directory
    rm -f "${archives_dir}/README.md" "${archives_dir}/LICENSE"

    if [ "${archive_count}" -eq 0 ]; then
        log_error "No binaries were archived"
        return 1
    fi
    if [ "${failed}" -ne 0 ]; then
        return 1
    fi

    log_success "Created archives in ${archives_dir}/"
}

generate_checksums() {
    log_step "Generating checksums"

    local bin_dir="${OUTPUT_DIR}/bin"

    if ! cd "${bin_dir}" 2>/dev/null; then
        log_error "Failed to change to bin directory: ${bin_dir}"
        return 1
    fi

    if ! find . -maxdepth 1 -name "${APP_NAME}-*" -type f | head -1 | grep -q .; then
        log_info "No build artifacts found in bin directory, skipping checksums"
        cd ../.. 2>/dev/null || true
        return 0
    fi

    # Use appropriate checksum command based on OS
    local checksum_cmd
    if command_exists md5sum; then
        checksum_cmd="md5sum"
    elif command_exists md5; then
        checksum_cmd="md5 -r" # -r for BSD md5 to match md5sum format
    else
        log_error "No checksum command available (md5sum or md5)"
        cd ../.. 2>/dev/null || true
        return 1
    fi

    if find . -maxdepth 1 -name "${APP_NAME}-*" -type f -print0 | xargs -0 $checksum_cmd >md5.txt 2>/dev/null; then
        local checksum_count=$(wc -l <md5.txt 2>/dev/null || echo "0")
        log_success "Generated checksums for ${checksum_count} files in bin/"
    else
        log_error "Failed to generate checksums"
        cd ../.. 2>/dev/null || true
        return 1
    fi

    if ! cd ../.. 2>/dev/null; then
        log_error "Failed to return to parent directory"
        return 1
    fi
}

prepare_docker_binaries() {
    log_step "Preparing Docker binaries"

    local docker_dir="${OUTPUT_DIR}/docker"

    # Create docker directory under OUTPUT_DIR
    if ! mkdir -p "${docker_dir}"; then
        log_error "Failed to create docker directory: ${docker_dir}"
        log_error "Current working directory: $(pwd)"
        log_error "Directory permissions: $(ls -la . 2>/dev/null || echo 'Cannot list directory')"
        return 1
    fi

    local platforms=(
        "x86_64:linux/amd64"
        "x86:linux/386"
        "armv7:linux/arm/v7"
        "arm64:linux/arm64"
    )

    local copied_count=0

    for platform in "${platforms[@]}"; do
        local arch="${platform%%:*}"
        local docker_platform="${platform#*:}"
        local binary_name="${APP_NAME}-linux-${arch}"
        local platform_dir="${docker_dir}/${docker_platform}"

        if ! mkdir -p "${platform_dir}"; then
            log_error "Failed to create directory: ${platform_dir}"
            log_error "Docker platform: ${docker_platform}"
            continue
        fi

        # Try to copy from binary file first
        if [ -f "${OUTPUT_DIR}/bin/${binary_name}" ]; then
            if cp "${OUTPUT_DIR}/bin/${binary_name}" "${platform_dir}/${APP_NAME}" 2>/dev/null; then
                log_success "Copied bin/${binary_name} → docker/${docker_platform}/${APP_NAME}"
                copied_count=$((copied_count + 1))
            else
                log_error "Failed to copy bin/${binary_name} to ${platform_dir}/${APP_NAME}"
            fi
        else
            log_warning "Binary not found: bin/${binary_name}"
        fi
    done

    if [ "${copied_count}" -ne "${#platforms[@]}" ]; then
        log_error "Prepared ${copied_count}/${#platforms[@]} Docker binaries"
        return 1
    fi
    log_success "Prepared ${copied_count} Docker binaries in ${docker_dir}/"
}

# =============================================================================
# Main Execution
# =============================================================================

show_usage() {
    echo "Usage: $0 <command> [os] [arch]"
    echo ""
    echo "Commands:"
    echo "  release              Build all platforms and create distribution packages"
    echo "  build <os> <arch>    Build for specific OS and architecture"
    echo "  desktop <arch>       Build the Windows desktop executable and installer"
    echo "  help                 Show this help message"
    echo ""
    echo "Supported OS:"
    echo "  linux, windows, darwin, android"
    echo ""
    echo "Supported architectures:"
    echo "  x86_64, arm64, armv7, x86"
    echo ""
    echo "Examples:"
    echo "  $0 build windows x86_64"
    echo "  $0 build linux x86_64"
    echo "  $0 build android arm64"
    echo "  $0 release"
}

validate_os_arch() {
    local os="$1"
    local arch="$2"

    # Validate OS
    case "$os" in
    "linux" | "windows" | "darwin" | "android") ;;
    *)
        log_error "Unsupported OS: $os"
        log_error "Supported OS: linux, windows, darwin, android"
        return 1
        ;;
    esac

    # Validate architecture
    case "$arch" in
    "x86_64" | "arm64" | "armv7" | "x86") ;;
    *)
        log_error "Unsupported architecture: $arch"
        log_error "Supported architectures: x86_64, arm64, armv7, x86"
        return 1
        ;;
    esac

    return 0
}

main() {
    case "${1:-}" in
    "build")
        if [ $# -ne 3 ]; then
            log_error "Build command requires OS and architecture"
            log_error "Usage: $0 build <os> <arch>"
            show_usage
            exit 1
        fi

        local os="$2"
        local arch="$3"

        if ! validate_os_arch "$os" "$arch"; then
            exit 1
        fi

        log_step "Starting single platform build"
        echo "📦 Building ${APP_NAME} ${GIT_VERSION} (${COMMIT_ID}) for ${os}/${arch}"
        echo ""

        # Setup
        if ! prepare_environment; then
            log_error "Failed to prepare build environment"
            exit 1
        fi

        # Build frontend
        if ! build_frontend; then
            log_error "Failed to build frontend"
            exit 1
        fi

        # Update price
        if ! update_price; then
            log_error "Failed to update price"
            exit 1
        fi

        if ! check_clean_tree; then
            exit 1
        fi

        # Build for specified platform
        log_step "Building binary"

        if ! build_standard "$os" "$arch"; then
            log_error "Failed to build ${os}/${arch}"
            exit 1
        fi

        log_step "Build completed"
        log_success "Binary ready: ${OUTPUT_DIR}/bin/${APP_NAME}-${os}-${arch}"
        ;;
    "desktop")
        if [ $# -ne 2 ]; then
            log_error "Desktop build requires architecture"
            log_error "Usage: $0 desktop [x86_64|arm64]"
            show_usage
            exit 1
        fi

        local arch="${2:-x86_64}"

        log_step "Starting desktop build"
        echo "📦 Building ${APP_NAME} desktop ${GIT_VERSION} (${COMMIT_ID}) for windows/${arch}"
        echo ""

        if ! prepare_environment; then
            log_error "Failed to prepare build environment"
            exit 1
        fi

        if ! build_frontend; then
            log_error "Failed to build frontend"
            exit 1
        fi

        if ! update_price; then
            log_error "Failed to update price"
            exit 1
        fi

        if ! check_clean_tree; then
            exit 1
        fi

        log_step "Building desktop binary"
        if ! build_desktop "${arch}"; then
            log_error "Failed to build desktop ${arch}"
            exit 1
        fi

        log_step "Packaging installer"
        if ! package_installer "${OUTPUT_DIR}/bin/${APP_NAME}-desktop-${arch}.exe" "${arch}"; then
            log_error "Installer packaging failed (NSIS)"
            exit 1
        fi

        log_step "Build completed"
        log_success "Desktop binary: ${OUTPUT_DIR}/bin/${APP_NAME}-desktop-${arch}.exe"
        log_success "Installer: ${OUTPUT_DIR}/installer/octopus-setup-*.exe"
        ;;
    "release")
        log_step "Starting release build"
        echo "📦 Building ${APP_NAME} ${GIT_VERSION} (${COMMIT_ID})"
        echo ""

        # Setup
        if ! prepare_environment; then
            log_error "Failed to prepare build environment"
            exit 1
        fi

        # Build frontend
        if ! build_frontend; then
            log_error "Failed to build frontend"
            exit 1
        fi

        # Update price
        if ! update_price; then
            log_error "Failed to update price"
            exit 1
        fi

        if ! check_clean_tree; then
            exit 1
        fi

        # Build for different platforms
        log_step "Building binaries"

        # Standard builds (pure Go, static binaries)
        if ! build_standard linux x86_64; then
            log_error "Failed to build Linux x86_64"
            exit 1
        fi
        if ! build_standard linux arm64; then
            log_error "Failed to build Linux arm64"
            exit 1
        fi
        if ! build_standard linux armv7; then
            log_error "Failed to build Linux armv7"
            exit 1
        fi
        if ! build_standard linux x86; then
            log_error "Failed to build Linux x86"
            exit 1
        fi
        if ! build_standard windows x86_64; then
            log_error "Failed to build Windows x86_64"
            exit 1
        fi
        if ! build_standard windows x86; then
            log_error "Failed to build Windows x86"
            exit 1
        fi
        if ! build_standard darwin arm64; then
            log_error "Failed to build Darwin arm64"
            exit 1
        fi
        if ! build_standard darwin x86_64; then
            log_error "Failed to build Darwin x86_64"
            exit 1
        fi

        # Post-processing
        if ! prepare_docker_binaries; then
            log_error "Failed to prepare Docker binaries"
            exit 1
        fi

        # Package deb/rpm (non-fatal if nfpm not installed)
        package_nfpm

        # Desktop build + installer (Windows GUI, no console)
        if ! build_desktop x86_64; then
            log_error "Failed to build desktop x86_64"
            exit 1
        fi
        if ! package_installer "${OUTPUT_DIR}/bin/${APP_NAME}-desktop-x86_64.exe" "x86_64"; then
            log_error "Failed to package installer"
            exit 1
        fi

        if ! generate_checksums; then
            log_error "Failed to generate checksums"
            exit 1
        fi

        if ! create_archives; then
            log_error "Failed to create archives"
            exit 1
        fi

        log_step "Build completed"
        log_success "All artifacts ready in ${OUTPUT_DIR}/"
        log_info "  • Binaries: ${OUTPUT_DIR}/bin/"
        log_info "  • Docker binaries: ${OUTPUT_DIR}/docker/"
        log_info "  • Archives: ${OUTPUT_DIR}/archives/"
        log_info "  • Packages: ${OUTPUT_DIR}/packages/"
        log_info "  • Desktop installer: ${OUTPUT_DIR}/installer/"
        ;;
    "help" | "-h" | "--help")
        show_usage
        ;;
    "")
        log_error "No command specified"
        show_usage
        exit 1
        ;;
    *)
        log_error "Unknown command: $1"
        show_usage
        exit 1
        ;;
    esac
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    main "$@"
fi
