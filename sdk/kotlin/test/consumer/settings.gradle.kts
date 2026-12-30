// 外部接入方的样子：只认 Maven 坐标。由 test/consumer.sh 复制到临时目录里跑。
pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
    plugins {
        val kotlin = "2.5.0"
        val agp = "9.5.3"
        id("org.jetbrains.kotlin.multiplatform") version kotlin
        id("org.jetbrains.kotlin.plugin.compose") version kotlin
        id("com.android.kotlin.multiplatform.library") version agp
        id("com.android.library") version agp
        id("com.android.application") version agp
    }
}

dependencyResolutionManagement {
    repositoriesMode = RepositoriesMode.FAIL_ON_PROJECT_REPOS
    repositories {
        exclusiveContent {
            forRepository { maven(File(providers.gradleProperty("parley.repo").get()).toURI()) }
            filter { includeGroup("dev.luminyra.parley") }
        }
        google()
        mavenCentral()
    }
}

rootProject.name = "parley-consumer"

include(":core-only", ":voice-only", ":app")
