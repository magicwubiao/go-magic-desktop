// Go Magic Desktop 的 mygo 发布配置。
//
// 用 TypeScript 而非 mygo.json，是为了让签名身份、证书路径、更新渠道等
// 从环境变量动态注入——这是商业发布（CI 用 Secrets 签名）所必需的。
// 本文件只导出一个普通对象，Node.js 22.6+ 可直接求值，无需任何 npm 包。

// 版本：build.sh 在打包时通过 VERSION 环境变量注入；未设置时用占位版本。
// 占位版本仅用于本地无 tag 的构建，正式发布务必打 v* tag。
const version = process.env.VERSION || "0.1.0";

// 更新签名公钥（可公开）：与之配套的私钥 secrets/mygo-update.key 绝不入库，
// 发布时通过 MYGO_UPDATER_PRIVATE_KEY 环境变量提供。
const UPDATE_PUBLIC_KEY = "Q41YSsKvY7V8L8BCWW6n7RffABIf/FZw/FB10ZNSGOw=";

// macOS 签名身份：CI/本机有 Developer ID 时注入完整字符串
// （形如 "Developer ID Application: MagicTech (TEAMID)"）；否则 ad hoc（"-"）。
const macSigningIdentity = process.env.MACOS_SIGNING_IDENTITY || "-";
// macOS 公证：有 keychain profile 才启用，避免本地构建因缺少公证凭据失败。
// CI 使用临时 keychain，需同时给出其路径。
const notaryProfile = process.env.NOTARY_KEYCHAIN_PROFILE;
const notaryKeychain = process.env.NOTARY_KEYCHAIN;

// Windows Authenticode 证书：有 .pfx 路径才签名，密码由
// MYGO_WINDOWS_CERTIFICATE_PASSWORD 环境变量提供。
const winCertificate = process.env.WINDOWS_CERTIFICATE_FILE;

export default {
  name: "Go Magic",
  slug: "go-magic-desktop",
  identifier: "cc.magictech.go-magic-desktop",
  version,
  copyright: "© 2026 MagicTech",
  publisher: "MagicTech",
  license: "MIT",
  main: ".",
  icon: "resources/icon.png",
  out: "dist",

  // 后端二进制放在 resources/<os>-<arch>/backend/ 平台专属目录，由 mygo 按目标平台
  // 自动合并到安装目录的 backend/go-magic(.exe)，避免与主程序 Go Magic.exe 混在
  // 安装根目录、让用户分不清该启动哪个。
  // 以下仅开发/构建期使用的文件不随安装包分发，保持安装目录整洁：
  //   - go-magic(.exe)：resources 根目录的当前平台后端，只是 go run/go test 的开发期产物；
  //   - icon.png：构建时已生成进 exe 图标 / AppIcon.icns，运行期不再读取；
  //   - tray.png：已通过 //go:embed 编进主程序（见 main.go）；
  //   - tray.miora：托盘图标设计源文件（已移出 resources，这里防御性保留）。
  resourcesExclude: ["go-magic", "go-magic.exe", "icon.png", "tray.png", "tray.miora"],

  // 签名更新的自动更新：从 GitHub Releases 读取更新清单。
  updates: {
    publicKey: UPDATE_PUBLIC_KEY,
    // 与发布仓库（git remote origin / CI 的 GITHUB_REPOSITORY）一致：
    // 更新清单随 release 上传到这里；可用 MYGO_UPDATE_REPO 显式覆盖。
    github: process.env.MYGO_UPDATE_REPO || process.env.GITHUB_REPOSITORY || "magicwubiao/go-magic-desktop",
  },

  windows: {
    displayName: "Go Magic",
    installDirName: "Go Magic",
    // 未注入证书时省略该字段，mygo 会生成未签名安装包（本地冒烟测试可用）。
    ...(winCertificate ? { certificate: winCertificate } : {}),
  },

  macos: {
    minimumSystemVersion: "12.0",
    signingIdentity: macSigningIdentity,
    ...(notaryProfile
      ? { notarize: { keychainProfile: notaryProfile, ...(notaryKeychain ? { keychain: notaryKeychain } : {}) } }
      : {}),
  },

  linux: {
    maintainer: "MagicTech <support@magictech.cc>",
    comment: "Go Magic Desktop - AI assistant powered by go-magic",
    categories: ["Utility", "Productivity"],
    command: "go-magic-desktop",
    formats: ["deb", "rpm", "pkgbuild"],
  },
};
