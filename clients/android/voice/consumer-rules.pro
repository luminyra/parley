# libwebrtc 从 C++ 按名字找 Java 类，它的 AAR 没有带规则。
-keep class org.webrtc.** { *; }
-keep class org.jni_zero.** { *; }
# 只有 WebRTC 自己的测试才用到，AAR 里没有。
-dontwarn org.jni_zero.JniZeroJni
