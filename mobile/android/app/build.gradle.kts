import java.io.FileInputStream
import java.util.Base64
import java.util.Properties

plugins {
    id("com.android.application")
    id("kotlin-android")
    // The Flutter Gradle Plugin must be applied after the Android and Kotlin Gradle plugins.
    id("dev.flutter.flutter-gradle-plugin")
}

// Release 签名从 android/key.properties 读取（不入库，见 android/.gitignore）。
// 该文件缺失时回落到 debug 签名，保证本地 `flutter run --release` 可用；
// 正式发版必须先跑 scripts/android_keystore.sh 生成 keystore 与 key.properties。
val keystoreProperties = Properties()
val keystorePropertiesFile = rootProject.file("key.properties")
val hasReleaseSigning = keystorePropertiesFile.exists()
if (hasReleaseSigning) {
    FileInputStream(keystorePropertiesFile).use { keystoreProperties.load(it) }
}

// 中国大陆纯运维控制台构建（通过 --dart-define=HOXI_CN_CONSOLE_MODE=true 或 -PhoxiCnConsole=true 触发）：
// 默认切换为独立中国大陆包名 work.hoxi.app（可通过 -PhoxiCnApplicationId 或 HOXI_CN_BUNDLE_ID 覆写），
// 与海外完整版 ai.hoxi.app 隔离，同时自动切换至无录音/语音权限的 src/cn/AndroidManifest.xml。
val isChinaConsoleBuild = run {
    if (project.findProperty("hoxiCnConsole")?.toString()?.equals("true", ignoreCase = true) == true) {
        true
    } else if (System.getenv("HOXI_CN_CONSOLE_MODE")?.equals("true", ignoreCase = true) == true) {
        true
    } else {
        val rawDefines = project.findProperty("dart-defines")?.toString().orEmpty()
        rawDefines.split(',').any { encoded ->
            val trimmed = encoded.trim()
            if (trimmed.isEmpty()) {
                false
            } else {
                try {
                    String(Base64.getDecoder().decode(trimmed), Charsets.UTF_8) ==
                        "HOXI_CN_CONSOLE_MODE=true"
                } catch (_: IllegalArgumentException) {
                    trimmed == "HOXI_CN_CONSOLE_MODE=true"
                }
            }
        }
    }
}

val cnApplicationId = (
    project.findProperty("hoxiCnApplicationId")?.toString()?.trim()?.takeIf { it.isNotEmpty() }
        ?: System.getenv("HOXI_CN_BUNDLE_ID")?.trim()?.takeIf { it.isNotEmpty() }
        ?: "work.hoxi.app"
)

android {
    namespace = "ai.hoxi.app"
    compileSdk = flutter.compileSdkVersion
    ndkVersion = flutter.ndkVersion

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }

    kotlinOptions { jvmTarget = JavaVersion.VERSION_17.toString() }

    buildFeatures {
        buildConfig = true
    }

    defaultConfig {
        applicationId = if (isChinaConsoleBuild) cnApplicationId else "ai.hoxi.app"
        minSdk = flutter.minSdkVersion
        targetSdk = flutter.targetSdkVersion
        versionCode = flutter.versionCode
        versionName = flutter.versionName
        buildConfigField("boolean", "HOXI_CN_CONSOLE_MODE", isChinaConsoleBuild.toString())
    }

    sourceSets {
        getByName("main") {
            if (isChinaConsoleBuild) {
                manifest.srcFile("src/cn/AndroidManifest.xml")
            }
        }
    }

    signingConfigs {
        create("release") {
            if (hasReleaseSigning) {
                keyAlias = keystoreProperties["keyAlias"] as String
                keyPassword = keystoreProperties["keyPassword"] as String
                // storeFile 相对 android/ 目录解析，例如 hoxi-release.jks
                storeFile = rootProject.file(keystoreProperties["storeFile"] as String)
                storePassword = keystoreProperties["storePassword"] as String
            }
        }
    }

    buildTypes {
        release {
            signingConfig = if (hasReleaseSigning) {
                signingConfigs.getByName("release")
            } else {
                signingConfigs.getByName("debug")
            }
        }
    }
}

flutter { source = "../.." }
