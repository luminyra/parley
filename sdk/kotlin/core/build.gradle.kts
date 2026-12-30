import org.jetbrains.kotlin.gradle.dsl.JvmTarget

plugins {
    alias(libs.plugins.kotlin.multiplatform)
    alias(libs.plugins.kotlin.serialization)
    alias(libs.plugins.android.kmp.library)
    `maven-publish`
}

description = "Parley 原生会议的领票、信令与双人语音状态机（Kotlin Multiplatform）"

kotlin {
    compilerOptions { allWarningsAsErrors = true }
    jvm { compilerOptions.jvmTarget = JvmTarget.JVM_17 }
    android {
        namespace = "dev.luminyra.parley.core"
        compileSdk { version = release(37) { minorApiLevel = 1 } }
        minSdk = 28
        compilerOptions { jvmTarget = JvmTarget.JVM_17 }
    }

    sourceSets {
        commonMain.dependencies {
            api(libs.coroutines.core)
            api(libs.ktor.client.core)
            implementation(libs.serialization.json)
        }
        commonTest.dependencies {
            implementation(kotlin("test"))
            implementation(libs.coroutines.test)
            implementation(libs.ktor.client.mock)
        }
        jvmTest {
            kotlin.srcDir(rootDir.resolve("shared-test"))
            dependencies {
                implementation(libs.ktor.client.okhttp)
                implementation(libs.webrtc.jvm)
                val mac = System.getProperty("os.name").startsWith("Mac")
                val arm = System.getProperty("os.arch") == "aarch64"
                val native = (if (mac) "macos" else "linux") + if (arm) "-aarch64" else "-x86_64"
                runtimeOnly("${libs.webrtc.jvm.get()}:$native")
            }
        }
    }
}

// 互通测试要真实的服务，由 test/interop.sh 给地址；平时跳过。
tasks.withType<Test>().configureEach {
    for (key in listOf("PARLEY_TEST_API", "PARLEY_TEST_KEY", "PARLEY_TEST_ADB", "PARLEY_TEST_SERIAL", "PARLEY_TEST_SHOT")) {
        providers.environmentVariable(key).orNull?.let { environment(key, it) }
    }
    // 联调连着外部进程，结果不能从缓存里拿。
    val live = providers.environmentVariable("PARLEY_TEST_API").isPresent
    outputs.upToDateWhen { !live }
    outputs.cacheIf { !live }
    testLogging { showStandardStreams = live }
}
