import org.jetbrains.kotlin.gradle.dsl.JvmTarget

plugins {
    alias(libs.plugins.android.library)
    alias(libs.plugins.kotlin.compose)
    `maven-publish`
}

description = "Parley 安卓多人媒体 SDK 与双人语音 Compose 界面"

android {
    namespace = "dev.luminyra.parley.voice"
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig {
        minSdk = 28
        testInstrumentationRunner = "androidx.test.runner.AndroidJUnitRunner"
        consumerProguardFiles("consumer-rules.pro")
    }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
    buildFeatures.compose = true
    lint { warningsAsErrors = true }
    publishing { singleVariant("release") { withSourcesJar() } }
    testOptions.unitTests.isIncludeAndroidResources = true
    sourceSets.getByName("androidTest").kotlin.directories.add(rootDir.resolve("shared-test").path)
}

kotlin.compilerOptions {
    jvmTarget = JvmTarget.JVM_17
    allWarningsAsErrors = true
}

publishing.publications.register<MavenPublication>("release") {
    afterEvaluate { from(components["release"]) }
}

dependencies {
    api(project(":core"))
    api(libs.webrtc.android)
    // VoiceMeeting 是公开的 @Composable，接入方编译时就要用到运行时；版本由 BOM 定，所以 BOM 也要传出去。
    api(platform(libs.compose.bom))
    api(libs.compose.runtime)
    implementation(libs.compose.ui)
    implementation(libs.compose.foundation)
    implementation(libs.compose.material3)
    implementation(libs.activity.compose)
    implementation(libs.lifecycle.runtime.compose)
    implementation(libs.lifecycle.viewmodel.compose)
    implementation(libs.coroutines.android)

    testImplementation(platform(libs.compose.bom))
    testImplementation(libs.compose.test.junit4)
    testImplementation(libs.junit)
    testImplementation(libs.robolectric)
    testImplementation(libs.coroutines.test)
    debugImplementation(platform(libs.compose.bom))
    debugImplementation(libs.compose.test.manifest)

    androidTestImplementation(platform(libs.compose.bom))
    androidTestImplementation(libs.compose.test.junit4)
    androidTestImplementation(libs.junit)
    androidTestImplementation(libs.androidx.test.core)
    androidTestImplementation(libs.androidx.test.runner)
    androidTestImplementation(libs.ktor.client.okhttp)
}
