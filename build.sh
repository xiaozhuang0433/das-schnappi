#!/bin/sh
# das-schnappi 的一键构建脚本：把代码拷到服务器上，执行它就得到 das-schnappi 镜像。
# 服务器上只需要装了 Docker：前端和 Go 都在构建过程里编译，不用在服务器上装 Node 和 Go。
#
# 用法（在代码目录里执行；拷贝之后没有执行权限时，改成 sh build.sh）：
#   ./build.sh                     构建出 das-schnappi:latest 和 das-schnappi:<版本号>
#   ./build.sh --version v1.0.0    指定版本号：写进程序，显示在控制台概览页，也是镜像的一个标签
#   ./build.sh --help              其余的选项，以及怎么换源、从头构建
#
# 代码目录是 git 仓库时，版本号取 git 的标签或提交号；不是（拷贝过去的）时用构建的时间。
# Docker 命令不在 PATH 里时用环境变量指定：DOCKER=/usr/local/bin/docker sh build.sh

set -eu

die() {
  printf '错误：%s\n' "$1" >&2
  exit 2
}

# 后面判断「参数里有没有这些字符」要按字符逐个来比，不看系统的语言设置
LC_ALL=C
export LC_ALL
# 不管从哪个目录执行，都在代码目录（这个脚本所在的地方）里构建
cd "$(dirname "$0")" || die "进不去代码目录（$0 所在的地方）"

usage() {
  cat <<'EOF'
用法：./build.sh [选项] [转给 docker build 的参数]

选项：
  --version 版本号   写进程序的版本号（显示在控制台概览页），也是镜像的一个标签。
                     只能用字母、数字、点、横线、下划线。不写时取 git 的标签或提交号
                     （有没提交的改动时后面带 -dirty）；代码目录不是 git 仓库时用构建的时间，
                     形如 dev.20261226.1630
  --name 镜像名      默认 das-schnappi。构建出 <镜像名>:latest 和 <镜像名>:<版本号>
  --dry-run          只打印要执行的 docker build 命令，不构建
  -h, --help         显示这份说明

其余参数原样转给 docker build，常用的：
  --no-cache                    不用构建缓存，从头构建
  --pull                        每次都取最新的基础镜像
  --build-arg 名字=值            换构建参数：NPM_REGISTRY（npm 源）、GOPROXY（Go 模块代理）、
                                NODE_IMAGE、GO_IMAGE、BASE_IMAGE（三个基础镜像），默认值见 Dockerfile 开头
  --platform linux/amd64        构建成别的架构（Docker 里要装了对应的模拟器）

例：
  ./build.sh
  ./build.sh --version v1.0.0
  ./build.sh --no-cache --build-arg GOPROXY=https://nexus.example.com/repository/go/
EOF
}

# 能用的版本号：字母、数字、点、横线、下划线。它有两个去处，都要迁就——
# 一是当镜像的标签；二是 Dockerfile 里把它替换进 RUN 命令（-X main.version=…），带空格或引号会让那条命令变样
valid_version() {
  [ "${#1}" -le 128 ] && printf '%s\n' "$1" | grep -Eq '^[A-Za-z0-9_][A-Za-z0-9._-]*$'
}

# 能用的镜像名：小写字母、数字、点、横线、下划线；可以带仓库地址（registry.example.com:5000/team/schnappi）。不含标签
valid_name() {
  printf '%s\n' "$1" | grep -Eq '^[a-z0-9][a-z0-9._-]*(:[0-9]+)?(/[a-z0-9][a-z0-9._-]*)*$'
}

# 把一条命令的各个词打印成一行：带空格、引号这类字符的词（和空词）加上单引号，打印出来的命令可以照着复制执行
print_command() {
  first=1
  for arg in "$@"; do
    [ "$first" -eq 1 ] || printf ' '
    first=0
    case "$arg" in
      ''|*[!A-Za-z0-9_./:,%+=@,-]*) printf "'%s'" "$(printf '%s' "$arg" | sed "s/'/'\\\\''/g")" ;;
      *) printf '%s' "$arg" ;;
    esac
  done
  printf '\n'
}

name=das-schnappi
version=
version_given=0
dry_run=0

# 自己认识的选项在这里处理；其余的（--no-cache、--build-arg 这些）挪到参数列表的末尾，
# 循环走完原来那几个之后 "$@" 里只剩它们，原样转给 docker build。left 记的是还没处理的、原来就有的参数个数
left=$#
while [ "$left" -gt 0 ]; do
  left=$((left - 1))
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --dry-run)
      dry_run=1
      shift
      ;;
    -n|--name|--version)
      [ "$left" -gt 0 ] || die "选项 $1 后面要跟一个值"
      left=$((left - 1))
      case "$1" in
        -n|--name) name="$2" ;;
        *) version="$2"; version_given=1 ;;
      esac
      shift 2
      ;;
    --name=*)
      name="${1#--name=}"
      shift
      ;;
    --version=*)
      version="${1#--version=}"
      version_given=1
      shift
      ;;
    --build-arg=VERSION=*)
      die "版本号用 --version 指定，不要用 --build-arg VERSION=…：那样程序里的版本号听 --build-arg 的，镜像的标签还是按 --version 打，两者对不上"
      ;;
    --build-arg)
      # 同上：--build-arg 后面跟的那个值要是 VERSION，就不让它过
      if [ "$left" -gt 0 ]; then
        case "$2" in
          VERSION=*) die "版本号用 --version 指定，不要用 --build-arg VERSION=…：那样程序里的版本号听 --build-arg 的，镜像的标签还是按 --version 打，两者对不上" ;;
        esac
      fi
      set -- "$@" "$1"
      shift
      ;;
    *)
      set -- "$@" "$1"
      shift
      ;;
  esac
done

valid_name "$name" || die "镜像名「$name」不能用：只能用小写字母、数字、点、横线、下划线，可以带仓库地址（如 registry.example.com:5000/team/schnappi）；标签不用写，按版本号自动加"
if [ "$version_given" -eq 1 ]; then
  valid_version "$version" \
    || die "版本号「$version」不能用：只能用字母、数字、点、横线、下划线，不能是空的（它既是镜像的标签，也要写进程序里）"
  version_from=命令行
else
  # git describe：有标签时是标签名，没有标签时是提交号，有没提交的改动时后面带 -dirty
  git_version=$(git describe --tags --always --dirty 2>/dev/null || :)
  # 代码目录就是这个仓库的根目录时才算（拷到别的仓库里面去的目录不算）
  if [ -n "$git_version" ] && [ "$(git rev-parse --show-toplevel 2>/dev/null || :)" = "$(pwd -P)" ] && valid_version "$git_version"; then
    version=$git_version
    version_from=git
  else
    version="dev.$(date +%Y%m%d.%H%M)"
    version_from=构建时间
    if [ -n "$git_version" ]; then
      printf '提示：git 给出的版本号「%s」里有不能当镜像标签的字符，改用构建时间。\n' "$git_version" >&2
    fi
  fi
fi

[ -f Dockerfile ] && [ -f go.mod ] && [ -f web/package-lock.json ] \
  || die "这个目录里的代码不完整（Dockerfile、go.mod、web/package-lock.json 要都在）：要把整个仓库拷过来再构建"

docker=${DOCKER:-docker}
# 版本号传给 Dockerfile；镜像打两个标签；解析时留下来的参数跟在后面。
# 镜像名后面紧跟冒号，要写成 ${name}：用 zsh 跑这个脚本时 "$name:latest" 会被当成给变量加 :l 修饰符（转小写），得出 das-schnappiatest
set -- --build-arg "VERSION=$version" -t "${name}:latest" -t "${name}:${version}" "$@" .

printf '代码目录：%s\n' "$PWD"
printf '版本号：%s（%s）\n' "$version" "$version_from"
printf '镜像：%s:latest、%s:%s\n' "$name" "$name" "$version"
printf '执行：'
print_command "$docker" build "$@"

if [ "$dry_run" -eq 1 ]; then
  exit 0
fi

command -v "$docker" >/dev/null 2>&1 \
  || die "找不到 $docker 命令。这个脚本只负责调用 Docker 来构建，服务器上要先装好 Docker；
Docker 不在 PATH 里时，用 DOCKER=/路径/docker sh build.sh 指定"

# 先确认连得上 Docker：刚装好的机器上常见的是 Docker 没启动，或者当前用户没有权限
if ! docker_err=$("$docker" info 2>&1 >/dev/null); then
  printf '连不上 Docker（%s info 没有成功）：\n' "$docker" >&2
  printf '%s\n' "$docker_err" | sed -n '1,5p' | sed 's/^/  /' >&2
  printf '%s\n' '常见原因：Docker 没有启动（sudo systemctl start docker）；或者当前用户没有权限，' \
    '把用户加进 docker 组后重新登录，或者用 sudo sh build.sh。' >&2
  exit 1
fi

start=$(date +%s)
rc=0
"$docker" build "$@" || rc=$?
if [ "$rc" -ne 0 ]; then
  printf '\n构建失败（退出码 %s），原因看上面的输出。常见的几种：\n' "$rc" >&2
  printf '%s\n' \
    '  基础镜像拉不下来：换镜像站，--build-arg NODE_IMAGE=… GO_IMAGE=… BASE_IMAGE=…，写法见 Dockerfile 开头' \
    '  npm 包、Go 模块下载失败：换源，--build-arg NPM_REGISTRY=… GOPROXY=…' \
    '  磁盘空间不够：df -h 看剩余空间' >&2
  exit "$rc"
fi

elapsed=$(( $(date +%s) - start ))
printf '\n构建完成，用了 %s 分 %s 秒：\n' "$((elapsed / 60))" "$((elapsed % 60))"
"$docker" images "$name" || :
printf '\n运行（配置存在数据卷里的数据库文件中，不挂数据卷的话容器一删配置就没了）：\n'
printf '  docker run -d --name schnappi -p 11435:11435 --restart unless-stopped -v schnappi-data:/app/data %s\n' "$name"
printf '第一次打开控制台要建登录账号，设置码在启动日志里：docker logs schnappi\n'
