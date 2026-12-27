package foundry_test

// Exported methods on private or alias receivers that the v1 surface already has,
// outside expr/datatable. Entries do not exempt other methods or receivers; the
// guard rejects stale entries.
var consumerAPIPrivateMethodExceptions = map[string]string{
	// Repeated-statement test logger implements slog.Handler.
	"testkit/dbassert.statementLogHandler": "Enabled Handle WithAttrs WithGroup",
	// Test log output implements io.Writer.
	"testkit.testOutput": "Write",
	// Marks a binding failure that no error translation may answer.
	"http.untranslatedError": "Unwrap",
	// Carries the name of a refused setting to the collection that holds it.
	"config.settingFailure": "Error Unwrap",
	// Carries a development tool's exit code as an error.
	"console.childFailure": "Error",
	// Lifecycle logger implements slog.Handler.
	"application.lifecycleHandler": "Enabled Handle WithAttrs WithGroup",
	// Existing schema transaction adapter.
	"application.schemaTransactor": "Transaction",
	// Existing slot API implementations and owned-reader adapters.
	"attachments.manySlot":       "Format",
	"attachments.oneSlot":        "Format",
	"attachments.verifiedReader": "Close Read",
	// Existing typed error adapters.
	"auth.failure": "Error Is Unwrap",
	// Existing availability error adapter.
	"auth/lockout.unavailable": "Error Is Unwrap",
	// Existing error and typed codec adapters.
	"auth/oauth.failureCode":  "Error",
	"auth/oauth.pendingCodec": "Format Parse",
	// Existing scoped cache interface adapters.
	"cache.snapshotAccess": "Add Exists Expire Forget Get Increment Put",
	"cache.taggedAccess":   "Add Exists Expire Forget Get Increment Put PutLeased",
	// Existing container/heap implementation.
	"cache/memory.expiryHeap": "Len Less Pop Push Swap",
	// Existing io.Writer implementation.
	"cli.helpWriter": "Write",
	// Existing database row and encryption adapters.
	"database.collectedRow": "FieldEncryption Scan",
	// Existing transaction, clock, executor, and audit codec adapters.
	"database/orm.auditKeyCodec":   "Bind ContainsCallbacks Decode",
	"database/orm.eachTransaction": "Transaction",
	"database/orm.fixedNow":        "Now",
	"database/orm.readExecutor":    "Query",
	// Existing database/sql and pgx protocol adapters.
	"database/postgres.arrayGetter":         "Dimensions Index IndexType",
	"database/postgres.arraySetter":         "ScanIndex ScanIndexType SetDimensions",
	"database/postgres.checkedValuer":       "Value",
	"database/postgres.checkedValuerPlan":   "Encode SetNext",
	"database/postgres.compositeGetter":     "Index IsNull",
	"database/postgres.compositeSetter":     "ScanIndex ScanNull",
	"database/postgres.encodeNativePlan":    "Encode",
	"database/postgres.encodePlainPlan":     "Encode",
	"database/postgres.encodeValuePlan":     "Encode",
	"database/postgres.envelopeEncodePlan":  "Encode SetNext",
	"database/postgres.envelopeScanPlan":    "Scan SetNext",
	"database/postgres.failedEncodePlan":    "Encode",
	"database/postgres.failedScanPlan":      "Scan",
	"database/postgres.multirangeGetter":    "Index IndexType IsNull Len",
	"database/postgres.multirangeSetter":    "ScanIndex ScanIndexType ScanNull SetLen",
	"database/postgres.privateSQLValue":     "Format",
	"database/postgres.protectedCodec":      "DecodeDatabaseSQLValue DecodeValue FormatSupported PlanEncode PlanScan PreferredFormat",
	"database/postgres.protectedConnection": "CheckNamedValue Close ContainsCallbacks ExecContext Prepare PrepareContext QueryContext",
	"database/postgres.protectedConnector":  "Connect Driver",
	"database/postgres.protectedRewriter":   "RewriteQuery",
	"database/postgres.protectedRows":       "ContainsCallbacks ScanColumn",
	"database/postgres.protectedStatement":  "ExecContext QueryContext",
	"database/postgres.rangeGetter":         "BoundTypes Bounds IsNull",
	"database/postgres.rangeSetter":         "ScanBounds ScanNull SetBoundTypes",
	"database/postgres.registrationPlan":    "Encode",
	"database/postgres.scanNativePlan":      "Scan",
	"database/postgres.scanPlainPlan":       "Scan",
	"database/postgres.scanValuePlan":       "Scan",
	// Existing bounded io.Reader implementations.
	"datatable/importer.budgetReader": "Close Read",
	"datatable/importer.csvGuard":     "Read",
	"datatable/importer.csvInput":     "Read",
	// Existing io.Writer implementation.
	"devserver.prefixWriter": "Write",
	// Existing bounded buffer and MIME io.Writer implementations.
	"email.boundedBuffer":   "String Write WriteString",
	"email.childPartWriter": "Write",
	// Existing net/smtp.Auth implementations.
	"email/smtp.loginAuth": "Next Start",
	"email/smtp.xoauth2":   "Next Start",
	// Existing plugin provider and task-name adapters.
	"foundation.pluginProvider": "Boot Dependencies ID Register",
	"foundation.taskName":       "String",
	// CLI kernel context overrides context.Context.Value.
	"foundation.cliKernelContext": "Value",
	// Existing HTTP, codec, body, diagnostic, and response-controller adapters.
	// Runtime proxy adapters implement io.Closer and native response control.
	// Strict transport implements native response controls; callback cancellation hides request values.
	"http.routerContinuation":      "ServeHTTP",
	"http.strictResponse":          "FlushError Header ReadFrom Unwrap Write WriteHeader",
	"http.callbackCancellation":    "Value",
	"http.replayCaptureBody":       "Close Read",
	"http.plainResponse":           "FlushError ReadFrom Unwrap Write WriteHeader",
	"http.plainHandshake":          "Write WriteHeader",
	"http.plainHijacker":           "Hijack",
	"http.spaRuntimeProxyBody":     "Close",
	"http.spaRuntimeHeadWriter":    "Unwrap Write",
	"http.assetBody":               "Close",
	"http.base64CookieCodec":       "Format Parse",
	"http.boolPathCodec":           "Format FoundryAdapter Parse",
	"http.compressionResponse":     "FlushError Header ReadFrom Unwrap Write WriteHeader",
	"http.compressionSink":         "Write",
	"http.cookieEncryptionError":   "Error",
	"http.cookieSignatureError":    "Error",
	"http.credentialCookieCodec":   "Format FoundryAdapter Parse",
	"http.declaredResponseError":   "Is Unwrap",
	"http.describedURLCodec":       "Format Parse",
	"http.enumURLCodec":            "Format Parse",
	"http.etagConditionWriter":     "WriteHeader",
	"http.etagResponse":            "FlushError Header ReadFrom Unwrap Write WriteHeader",
	"http.fileRangeErrorWriter":    "Unwrap WriteHeader",
	"http.fileReader":              "Close Read Seek",
	"http.fileResponseWriter":      "Header ReadFrom Write WriteHeader",
	"http.floatPathCodec":          "Format FoundryAdapter Parse",
	"http.idempotencyRetryError":   "Unwrap",
	"http.integerPathCodec":        "Format FoundryAdapter Parse",
	"http.localizedResponseWriter": "FlushError ReadFrom Unwrap",
	"http.metadataByteCounter":     "Write",
	"http.modelIDPathCodec":        "Format FoundryAdapter Parse",
	"http.multipartSource":         "Read",
	"http.observedResponse":        "FlushError Header ReadFrom Unwrap Write WriteHeader",
	"http.rateLimitRejection":      "Error Is",
	"http.rawBodyReader":           "Read",
	"http.refreshClearingWriter":   "Unwrap Write WriteHeader",
	"http.responseBuffer":          "ReadAt",
	"http.responseController":      "EnableFullDuplex Hijack Unwrap",
	"http.responseError":           "Error FoundryDiagnostic Is Unwrap",
	"http.responseFlusher":         "Flush",
	"http.responseHijacker":        "Hijack",
	"http.responsePusher":          "Push",
	"http.routingResponse":         "Header Write WriteHeader",
	"http.signedURLError":          "Error",
	"http.stringPathCodec":         "Format FoundryAdapter Parse",
	"http.textPathCodec":           "Format Parse",
	// Existing endpoint and cursor codec adapters.
	"http/pagination.cursorCodec": "Format Parse",
	// Reads the headers of coded AVIF frames through the codec's av1.Accelerator interface.
	"imaging.avifHeadersOnly": "Decode FreeSurface NewSurface",
	// Existing bounded io.Writer and image protocol adapters.
	"imaging.boundedOutput": "Write",
	"imaging.eightBitImage": "ColorModel",
	"imaging.rgbaPNGFrame":  "Opaque",
	"imaging.webpOutput":    "Write",
	// Existing error classification adapters.
	"jobs.payloadError":   "Error Unwrap",
	"jobs.permanentError": "Error Unwrap",
	// Existing container/heap implementation.
	"lease/memory.expiryHeap": "Len Less Pop Push Swap",
	// Existing slog.Handler, io.Writer, and connection adapters.
	"logging.correlationHandler": "Enabled Handle WithAttrs WithGroup",
	"logging.customHandler":      "Enabled Handle WithAttrs WithGroup",
	"logging.rotatingFile":       "Close Write",
	"logging.severityHandler":    "Enabled Handle WithAttrs WithGroup",
	"logging.severityWriter":     "Write",
	"logging.stackHandler":       "Enabled Handle WithAttrs WithGroup",
	"logging.syslogConnection":   "Close",
	// Existing typed metadata slot implementation.
	"metadata.valueSlot": "Format",
	// Handler and key codec error adapters.
	"pubsub.handlerFailure": "Error Unwrap",
	"pubsub.keyFailure":     "Error Unwrap",
	// Existing stream interface implementation.
	"pubsub/memory.stream": "Close Done Err FoundryAdapter Next",
	// Existing container/heap implementation.
	"ratelimit/memory.expiries": "Len Less Pop Push Swap",
	// Existing stream and TLS protocol adapters.
	"redis.containedTLSConn": "Close Read SyscallConn Write",
	"redis.subscription":     "Close Done Err FoundryAdapter Next",
	"redis.tlsReader":        "Read",
	"redis.tlsSessionCache":  "Get Put",
	"redis.tlsSigner":        "Public Sign SignMessage",
	"redis.tlsWriter":        "Write",
	// Existing bounded I/O implementations.
	"sanitize.boundedOutput": "Write",
	"sanitize.contextInput":  "Read",
	// Existing owned io.Reader implementations.
	"storage.ownedReader": "Close Read",
	"storage.piecewise":   "Read",
	"storage.putReader":   "Read",
	"storage.seekReader":  "Close Read Seek",
	// Existing heap and io.ReadCloser implementations.
	"storage/local.candidates":   "Len Less Pop Push Swap",
	"storage/local.objectReader": "Close Read",
	// Existing multipart io.Writer implementation.
	"storage/s3.multipartWriter": "Write",
	// Existing fault-injection io.Reader implementation.
	"testkit/storage.brokenReader": "Read",
	// Existing typed translation slot implementation.
	"translations.textSlot": "Format",
	// Existing JSON encoding io.Writer implementation.
	"value.jsonOutput": "Write",
	// Existing failure sink implementation.
	"webhook/outbound.deliverySink": "RecordFailure",
	// Existing delivery error adapters.
	"websocket.clusterError": "Error Unwrap",
	"websocket.notPublished": "Error Unwrap",
	// Cluster upgrade implements native HTTP response and hijack interfaces.
	"websocket.clusterHandshake": "Header Unwrap Write WriteHeader WriteHeaderNow",
	"websocket.clusterHijacker":  "Hijack",
}
