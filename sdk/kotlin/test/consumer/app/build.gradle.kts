// README 里写的接入方式。release 开 R8，而且不加任何自己的规则。
plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.plugin.compose")
}

android {
    namespace = "consumer.app"
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig {
        applicationId = "consumer.app"
        minSdk = 28
        targetSdk = 36
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildTypes.getByName("release") {
        isMinifyEnabled = true
        isShrinkResources = true
        proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
    }
}

dependencies {
    implementation("dev.luminyra.parley:voice:${providers.gradleProperty("parley.version").get()}")
    implementation("io.ktor:ktor-client-okhttp:3.6.3")
    implementation("androidx.activity:activity-compose:1.13.1")
}
