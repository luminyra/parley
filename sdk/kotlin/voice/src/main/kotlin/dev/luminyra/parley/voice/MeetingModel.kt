package dev.luminyra.parley.voice

import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import dev.luminyra.parley.VoiceCall
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch

/** 转屏时通话不断。不向 SavedState 写任何凭证。 */
internal class MeetingModel(val routes: AudioRoutes) : ViewModel() {
    /** 活得比页面久，页面每次组合时更新，加入时用最近的一个。 */
    lateinit var newCall: (microphone: Boolean) -> VoiceCall
    var call by mutableStateOf<VoiceCall?>(null)
        private set
    var backgrounded by mutableStateOf(false)
        private set
    private var job: Job? = null

    fun join(microphone: Boolean) {
        if (job?.isActive == true && call != null) return
        val previous = job
        val next = newCall(microphone)
        call = next
        backgrounded = false
        job = viewModelScope.launch {
            previous?.join() // 上一次的录音设备放开以后再开。
            routes.open(onInterrupted = { next.setMicrophone(false) })
            try {
                next.run()
            } finally {
                routes.close()
            }
        }
    }

    fun leave() {
        call = null
        job?.cancel()
    }

    /** 没有前台服务，退到后台系统会掐掉采集，所以直接断开并说明。 */
    fun background() {
        if (job?.isActive != true || call == null) return
        leave()
        backgrounded = true
    }
}
