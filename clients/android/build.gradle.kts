// 插件在这里声明一次，版本见 gradle/libs.versions.toml。
plugins {
    alias(libs.plugins.kotlin.multiplatform) apply false
    alias(libs.plugins.kotlin.serialization) apply false
    alias(libs.plugins.kotlin.compose) apply false
    alias(libs.plugins.android.kmp.library) apply false
    alias(libs.plugins.android.library) apply false
    alias(libs.plugins.android.application) apply false
}

// core 和 voice 共用的发布信息。没有配置任何远端；只有给了 parley.repo（本机目录）才能 publish。
subprojects {
    plugins.withId("maven-publish") {
        val module = name
        configure<PublishingExtension> {
            providers.gradleProperty("parley.repo").orNull?.let { path ->
                repositories.maven {
                    name = "local"
                    url = File(path).also { require(it.isAbsolute) { "parley.repo 要写绝对路径" } }.toURI()
                }
            }
            publications.withType<MavenPublication>().configureEach {
                pom {
                    name = "Parley $module"
                    description = provider { project.description }
                    url = "https://github.com/luminyra/parley"
                    scm { url = "https://github.com/luminyra/parley" }
                }
            }
        }
    }
}
