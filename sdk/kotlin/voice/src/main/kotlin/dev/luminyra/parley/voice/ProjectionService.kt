package dev.luminyra.parley.voice

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.graphics.drawable.Icon
import android.os.Build
import android.os.IBinder
import java.util.UUID
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.selects.select
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout

private const val channel = "parley_screen_share"
private const val notificationId = 0x506172
private const val start = "dev.luminyra.parley.START_PROJECTION"
private const val stop = "dev.luminyra.parley.STOP_PROJECTION"

// 服务和调用者在同一进程的主线程交接。授权 Intent 从不传给服务，也不写入磁盘。
private class ProjectionRequest(val stopped: CompletableDeferred<Unit>) {
    val id = UUID.randomUUID().toString()
    val ready = CompletableDeferred<Unit>()
    var service: ProjectionService? = null
}

private var pending: ProjectionRequest? = null

internal suspend fun withProjectionService(context: Context, stopped: CompletableDeferred<Unit>, share: suspend () -> Unit) =
    withContext(Dispatchers.Main.immediate) {
        check(pending == null) { "其他屏幕共享正在进行" }
        val request = ProjectionRequest(stopped)
        val service = Intent(context, ProjectionService::class.java)
        pending = request
        try {
            context.startForegroundService(Intent(service).setAction(start).putExtra("request", request.id))
            withTimeout(10_000) { select<Unit> { stopped.onAwait { }; request.ready.onAwait { } } }
            if (!stopped.isCompleted) share()
        } finally {
            pending = null
            // 尚未派送的 START 必须先调用 startForeground，再由服务自行结束。
            request.service?.stopSelf()
        }
    }

/** 由 NativeMeeting.shareScreen 启动的私有 Android 组件。进程重启后不恢复旧授权。 */
class ProjectionService : Service() {
    private var owner: ProjectionRequest? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val id = intent?.getStringExtra("request")
        if (intent == null || id == null) { stopSelfResult(startId); return START_NOT_STICKY }
        val request = pending?.takeIf { it.id == id }
        when (intent.action) {
            stop -> if (request != null) request.stopped.complete(Unit) else if (pending == null) stopSelfResult(startId)
            start -> try {
                val notification = notification(id)
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                    startForeground(notificationId, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_MEDIA_PROJECTION)
                } else startForeground(notificationId, notification)
                if (request == null) stopSelfResult(startId) else {
                    owner = request
                    request.service = this
                    request.ready.complete(Unit)
                }
            } catch (e: RuntimeException) {
                request?.ready?.completeExceptionally(e)
                stopSelfResult(startId)
            }
        }
        return START_NOT_STICKY
    }

    private fun notification(id: String): Notification {
        val manager = checkNotNull(getSystemService(NotificationManager::class.java))
        manager.createNotificationChannel(NotificationChannel(channel, getString(R.string.parley_share_channel), NotificationManager.IMPORTANCE_LOW))
        val immutable = PendingIntent.FLAG_IMMUTABLE
        // 每次共享使用独立的通知操作。旧通知不能停止刚开始的另一场共享。
        val stopIntent = Intent(this, ProjectionService::class.java).setAction(stop).addCategory(id).putExtra("request", id)
        val action = PendingIntent.getService(this, 0, stopIntent, immutable)
        return Notification.Builder(this, channel)
            .setSmallIcon(R.drawable.parley_screen_share)
            .setContentTitle(getString(R.string.parley_sharing))
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .addAction(Notification.Action.Builder(Icon.createWithResource(this, R.drawable.parley_screen_share), getString(R.string.parley_stop_sharing), action).build())
            .apply {
                packageManager.getLaunchIntentForPackage(packageName)?.let {
                    setContentIntent(PendingIntent.getActivity(this@ProjectionService, 0, it, immutable))
                }
            }
            .build()
    }

    override fun onDestroy() {
        owner?.let { request ->
            request.service = null
            request.stopped.complete(Unit)
            request.ready.completeExceptionally(IllegalStateException("屏幕共享服务已停止"))
        }
        owner = null
        stopForeground(STOP_FOREGROUND_REMOVE)
        super.onDestroy()
    }
}
