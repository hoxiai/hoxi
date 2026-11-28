package ai.hoxi.app

import android.content.Intent
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine

class MainActivity : FlutterActivity() {
    private var filesPlugin: HoxiFilesPlugin? = null

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        filesPlugin?.destroy()
        filesPlugin = HoxiFilesPlugin(this).also {
            it.attach(flutterEngine.dartExecutor.binaryMessenger)
        }
    }

    @Deprecated("Deprecated in Java")
    override fun onActivityResult(requestCode: Int, resultCode: Int, data: Intent?) {
        if (filesPlugin?.onActivityResult(requestCode, resultCode, data) == true) {
            return
        }
        super.onActivityResult(requestCode, resultCode, data)
    }

    override fun onDestroy() {
        filesPlugin?.destroy()
        filesPlugin = null
        super.onDestroy()
    }
}
