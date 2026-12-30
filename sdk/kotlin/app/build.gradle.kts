import org.jetbrains.kotlin.gradle.dsl.JvmTarget

plugins {
    alias(libs.plugins.android.application)
    alias(libs.plugins.kotlin.compose)
}

// 手试用的壳，不是产品。
android {
    namespace = "dev.luminyra.parley.app"
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig {
        applicationId = "dev.luminyra.parley.app"
        minSdk = 28
        // 只在 36 的系统上测过。
        //noinspection OldTargetApi
        targetSdk = 36
        versionCode = 1
        versionName = version.toString()
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures.compose = true
    buildTypes.getByName("release") {
        isMinifyEnabled = true
        isShrinkResources = true
        proguardFiles(getDefaultProguardFile("proguard-android-optimize.txt"))
    }
    lint { warningsAsErrors = true }
}

kotlin.compilerOptions {
    jvmTarget = JvmTarget.JVM_17
    allWarningsAsErrors = true
}

dependencies {
    implementation(project(":voice"))
    implementation(platform(libs.compose.bom))
    implementation(libs.compose.ui)
    implementation(libs.compose.foundation)
    implementation(libs.compose.material3)
    implementation(libs.activity.compose)
    implementation(libs.lifecycle.viewmodel.compose)
    implementation(libs.ktor.client.okhttp)
}
