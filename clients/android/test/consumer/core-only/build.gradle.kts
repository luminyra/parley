import org.jetbrains.kotlin.gradle.dsl.JvmTarget

// 只依赖 core：公共代码和两个目标都要能编译，公开接口用到的类型必须随它传过来。
plugins {
    id("org.jetbrains.kotlin.multiplatform")
    id("com.android.kotlin.multiplatform.library")
}

kotlin {
    jvm { compilerOptions.jvmTarget = JvmTarget.JVM_17 }
    android {
        namespace = "consumer.core"
        compileSdk { version = release(37) { minorApiLevel = 1 } }
        minSdk = 28
        compilerOptions { jvmTarget = JvmTarget.JVM_17 }
    }
    sourceSets {
        commonMain.dependencies { implementation("dev.luminyra.parley:core:${providers.gradleProperty("parley.version").get()}") }
        commonTest.dependencies { implementation(kotlin("test")) }
    }
}
