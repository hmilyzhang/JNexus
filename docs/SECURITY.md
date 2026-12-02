# Security Advisories — CVE Patch Log & Exemptions

> 安全漏洞处理记录:每次镜像扫描(CI 构建 / Docker Scout)发现的问题按版本记录在此。
> 修复类条目随版本发布;不适用条目给出豁免理由,重扫后仍有即属预期。
>
> This file tracks every CVE finding from container scans, per release: what was
> fixed (with the fixing version) and what is exempted (with the reason it does
> not apply to JNexus). Exempted findings are expected to reappear on every scan.

**处理原则 / Policy**

- 2.113 起运行镜像为 **`FROM scratch`**(静态编译的 JNexus 二进制 + 前端 + 系统信任根),不含任何 apk 包、shell 或 libc。此前每轮都要追的 `alpine/busybox`、`alpine/musl`、`alpine/openssl`、`alpine/zlib` 等基础镜像包漏洞自该版本起**不再存在于镜像中**;alpine 只留在构建阶段,不随镜像发布。
- Since 2.113 the runtime image is **`FROM scratch`** (the statically linked JNexus binary, the frontend and the OS trust bundle): no apk packages, shell or libc. The base-image package findings that had to be chased every round (`alpine/busybox`, `alpine/musl`, `alpine/openssl`, `alpine/zlib`, ...) **no longer exist in the image**; alpine remains in build stages only and is not published.
- 此后镜像的漏洞面只剩 Go 二进制自身:标准库取决于构建镜像的补丁版本(`golang:<x.y.z>-alpine`,每次构建重新编译),第三方模块取决于 `backend/go.mod`。有修复版的一律随下个版本修复;上游确无修复版的逐条评估运行时可达性,不可达则记录豁免,等待上游修复后自然消除。
- The remaining CVE surface is the Go binary itself: the standard library comes from the builder image's patch release (`golang:<x.y.z>-alpine`, recompiled on every build), third-party modules from `backend/go.mod`. Anything with an available fix is patched in the next release; findings without an upstream fix are assessed for runtime reachability — unreachable ones are exempted here until upstream ships a fix.
- 2.112 及更早版本为 alpine 基底:JNexus 二进制一直是 `CGO_ENABLED=0` 静态编译,不链接 zlib/musl/openssl 等系统库,基础镜像层(apk 包)的漏洞只有运行时真的会执行到对应程序才算暴露。
- 2.112 and earlier used an alpine base: the JNexus binary has always been statically linked, so apk findings only counted as exposed when the affected program was actually executed at runtime.

## 修复记录 / Patch log

| 版本 | 日期 | CVE | 严重度 | 组件 | 处理 |
| --- | --- | --- | --- | --- | --- |
| 2.113 | 2026-12-03 | 基础镜像包漏洞整类(CVE-2025-60876 busybox wget;busybox / musl / openssl / zlib 的后续批次) | — | apk / alpine 基础镜像 | 运行镜像改为 **`FROM scratch`**:镜像内不再有任何 apk 包、shell 与 libc,该类扫描项自此消失。入口脚本改为二进制内置的 `-init`(数据卷文件格式不变),busybox `ping` 改为纯 Go ICMP(非特权套接字,compose 已声明 `net.ipv4.ping_group_range`)。Go 侧的漏洞面不变,仍靠构建镜像补丁版本与模块升级处理 |
| 2.112 | 2026-12-03 | CVE-2026-95691 及 openssl 批次(共 12 条:95691 8.1 / 107493 7.7 / 88823、95692、121482、124709、84786、107494、107496 7.5 ×7 / 84785、88822 6.5 ×2) | High 8.1–7.5 ×9、Medium 6.5 ×2 等 | apk / alpine/openssl 3.5.9-r0 | 无需改代码:修复版 openssl **3.5.9-r1** 已进 3.22 仓库,重建即由 `apk upgrade` 自动带上 |
| 2.112 | 2026-12-03 | CVE-2026-140044 | High 8.7 | apk / alpine/busybox 1.37.0-r20 | 同上:修复版 busybox **1.37.0-r21** 已进 3.22 仓库,重建自动带上 |
| 2.112 | 2026-12-03 | CVE-2026-97054 | Medium 5.9( tracker 评 High 7.8) | golang / stdlib(net/http,MaxBytesReader 超限可致 HTTP/1 服务 panic) | 构建镜像钉住 **golang:1.27.4-alpine**(修复版 1.26.11 / 1.27.4),随构建重编译;此后 Go 补丁版本按需跟进 |
| 2.111 | 2026-11-11 | CVE-2026-78661 / CVE-2026-97045 | High 7.5 / Medium 6.1 | golang.org/x/net | 升级 x/net v0.60.0 → **v0.62.0** |
| 2.111 | 2026-11-11 | CVE-2026-111943 | Medium 6.8 | golang / stdlib(crypto/x509) | 构建镜像 golang:1.26-alpine → **golang:1.27-alpine**(修复版 1.26.10 / 1.27.3;不受影响版本:1.26.10+, 1.27.3+),随构建重编译 |
| 2.111 | 2026-11-11 | CVE-2026-4738 | Critical 9.4 | apk / alpine/zlib 1.3.2-r1 | 无需改代码:修复版 zlib 1.4-r0 已进 3.22 仓库,重建即由 `apk upgrade` 自动带上 |
| 2.111 | 2026-11-11 | CVE-2026-107891 | High 8.1 | apk / alpine/musl 1.2.5-r12 | 同上:修复版 musl 1.2.5-r13 已进 3.22 仓库,重建自动带上 |
| 2.110 | 2026-10-10 | CVE-2026-78663 | Critical 9.1 | golang.org/x/net | 升级 x/net v0.58.0 → **v0.60.0** |
| 2.110 | 2026-10-10 | CVE-2026-78669 / CVE-2026-78660 / CVE-2026-78659 | High 7.5 ×3 | golang.org/x/net | 同上(同一升级覆盖) |
| 2.109 | 2026-10-10 | CVE-2026-85091 | High 8.3 | apk / alpine/zlib 1.3.2-r0 | Dockerfile 运行层加 `apk upgrade --no-cache`,每次构建拉取分支安全修复(zlib → 1.3.2-r1);基础镜像其余有修复版的 CVE 同步清除 |
| 2.101 | 2026-10-09 | CVE-2026-78662 / CVE-2026-56855 / GO-2026-5932 | High 7.5 | golang.org/x/crypto | x/crypto v0.55.0 → v0.57.0 |
| 2.101 | 2026-10-09 | CVE-2026-2303 | Medium 6.9 | go.mongodb.org/mongo-driver | v1.13.1 → v1.17.10 |
| 2.101 | 2026-10-09 | CVE-2026-32952 | Medium 5.3 | github.com/Azure/go-ntlmssp | → v0.1.1 |
| 2.101 | 2026-10-09 | CVE-2025-60876 | Medium 6.5 | apk / alpine/busybox | 基础镜像 alpine:3.20 → 3.22(busybox 1.36 → 1.37,该 CVE 上游当时无修复版,见豁免) |

## 豁免说明 / Exemptions

当前无豁免项。

2.112 及更早版本唯一的一条豁免(CVE-2025-60876,Medium 6.5,busybox 的 wget 小程序,所有 alpine 分支含 edge 均无修复版)已随 2.113 的 scratch 基底改造**消除**:镜像里不再有 busybox,内部 CA 证书改由 Go 标准库拉取,无需豁免。回滚到 ≤ 2.112 的 alpine 基底镜像时该条豁免重新适用。

There are no exemptions at present.

The single exemption of 2.112 and earlier (CVE-2025-60876, Medium 6.5, the busybox wget applet, no fix in any alpine branch including edge) was **cleared** by the scratch runtime in 2.113: the image no longer contains busybox, and `JNEXUS_TRUST_CA_URL` is fetched with the Go standard library instead. The exemption applies again if an alpine-based image (≤ 2.112) is rolled back to.

> 豁免不等于忽略:每条豁免都要注明消除条件,上游发版后通过日常重建(升级依赖 / 构建镜像补丁版本)自动收敛,无需改代码。
> Exempted ≠ ignored: each entry must state its clearing condition; routine rebuilds (dependency upgrades / builder patch releases) pick up upstream fixes automatically.
