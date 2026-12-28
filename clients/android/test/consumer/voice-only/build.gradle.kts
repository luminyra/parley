// 只依赖 voice，别的什么都不加：它没把公开接口用到的类型传出来，这里就编译不过。
plugins {
    id("com.android.library")
    id("org.jetbrains.kotlin.plugin.compose")
}

android {
    namespace = "consumer.voice"
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig { minSdk = 28 }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}

dependencies {
    implementation("dev.luminyra.parley:voice:${providers.gradleProperty("parley.version").get()}")
}
