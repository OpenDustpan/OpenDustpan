"""The provider of the journal corpus: package corpus, resource corpus:index:Thing.

The inputs of a Thing say what each call does, so that a program can drive each
kind of journal entry of the Pulumi CLI without a cloud. The provider keeps no
state. The tests give it two paths in the environment:

- CORPUS_CLOUD: a file with what changed outside the program. A line "a" says
  that the resource a is gone. A line "a=text" says that its value is now text.
- CORPUS_MARKER: a file that a create or an update with slow: true makes before
  it waits.
"""

import json
import os
import sys
import threading
import time
from concurrent import futures

import grpc
from google.protobuf import any_pb2, empty_pb2, json_format, struct_pb2
from google.rpc import status_pb2
from pulumi.runtime.proto import plugin_pb2, provider_pb2, provider_pb2_grpc

VERSION = "1.0.0"
SLOW_SECONDS = 300
SETTLE_SECONDS = 2
SIGNATURE_KEY = "4dabf18193072939515e22adb298388d"
BYTE_STRING_SIGNATURE = "803fd3297a5875dc03ca845dda5d2a98"
# The bytes ff fe 00: they are not valid UTF-8.
RAW_BYTES = {SIGNATURE_KEY: BYTE_STRING_SIGNATURE, "value": "//4A"}

INPUTS = {
    "value": {"type": "string", "description": "A change updates the resource in place."},
    "key": {"type": "string", "description": "A change replaces the resource."},
    "deleteFirst": {"type": "boolean", "description": "A replacement deletes the old resource first."},
    "fail": {"type": "boolean", "description": "The create or the update fails."},
    "partial": {"type": "boolean", "description": "The create makes the resource and then fails."},
    "failDelete": {"type": "boolean", "description": "The delete fails, unless the resource is gone."},
    "slow": {"type": "boolean", "description": "The create or the update waits after it writes the marker file."},
    "raw": {"type": "boolean", "description": "The output bytes holds bytes that are not UTF-8."},
    "early": {"type": "boolean", "description": "The provider asks for a refresh before each update."},
}

SCHEMA = {
    "name": "corpus",
    "version": VERSION,
    "language": {},
    "resources": {
        "corpus:index:Thing": {
            "inputProperties": INPUTS,
            "properties": {**INPUTS, "bytes": {"type": "string"}},
        }
    },
}


def fields(struct):
    return json_format.MessageToDict(struct)


def struct(values):
    out = struct_pb2.Struct()
    out.update(values)
    return out


def name_of(urn):
    return urn.rsplit("::", 1)[1]


def outputs(news):
    if news.get("raw"):
        return struct({**news, "bytes": RAW_BYTES})
    return struct(news)


def cloud():
    """What changed outside the program: a name gives None if the resource is gone."""
    path = os.environ.get("CORPUS_CLOUD", "")
    if not path or not os.path.exists(path):
        return {}
    with open(path, encoding="utf-8") as lines:
        pairs = [line.partition("=") for line in lines.read().split()]
    return {name: value if sep else None for name, sep, value in pairs}


def is_gone(urn):
    return cloud().get(name_of(urn), "") is None


def wait_for_kill(urn):
    # The CLI has sent the begin entry of this step. The wait gives a save that
    # is still on its way time to reach the server.
    time.sleep(SETTLE_SECONDS)
    with open(os.environ["CORPUS_MARKER"], "w", encoding="utf-8") as marker:
        marker.write(name_of(urn))
    time.sleep(SLOW_SECONDS)


class Provider(provider_pb2_grpc.ResourceProviderServicer):
    def Handshake(self, request, context):
        out = provider_pb2.ProviderHandshakeResponse(accept_secrets=True, accept_resources=True, accept_outputs=True)
        if "accepts_byte_string" in out.DESCRIPTOR.fields_by_name:
            out.accepts_byte_string = True
        return out

    def Parameterize(self, request, context):
        return provider_pb2.ParameterizeResponse(name="corpus-ext", version=VERSION)

    def GetSchema(self, request, context):
        return provider_pb2.GetSchemaResponse(schema=json.dumps(SCHEMA))

    def GetPluginInfo(self, request, context):
        return plugin_pb2.PluginInfo(version=VERSION)

    def CheckConfig(self, request, context):
        return provider_pb2.CheckResponse(inputs=request.news)

    def DiffConfig(self, request, context):
        return provider_pb2.DiffResponse(changes=provider_pb2.DiffResponse.DIFF_NONE)

    def Configure(self, request, context):
        return provider_pb2.ConfigureResponse(acceptSecrets=True, acceptResources=True, acceptOutputs=True)

    def Check(self, request, context):
        return provider_pb2.CheckResponse(inputs=request.news)

    def Diff(self, request, context):
        olds, news = fields(request.old_inputs), fields(request.news)
        changed = sorted(k for k in {*olds, *news} if olds.get(k) != news.get(k))
        if not changed:
            return provider_pb2.DiffResponse(changes=provider_pb2.DiffResponse.DIFF_NONE)
        return provider_pb2.DiffResponse(
            changes=provider_pb2.DiffResponse.DIFF_SOME,
            diffs=changed,
            replaces=[k for k in changed if k == "key"],
            deleteBeforeReplace="key" in changed and bool(news.get("deleteFirst")),
        )

    def Create(self, request, context):
        news = fields(request.properties)
        out = {"id": name_of(request.urn) + "-" + str(news.get("key", "0")), "properties": outputs(news)}
        if request.preview:
            return provider_pb2.CreateResponse(**out)
        if news.get("slow"):
            wait_for_kill(request.urn)
        if news.get("partial"):
            return self.partial(context, news, out)
        if news.get("fail"):
            context.abort(grpc.StatusCode.UNKNOWN, "the program asks for a failure")
        return provider_pb2.CreateResponse(refresh_before_update=bool(news.get("early")), **out)

    def partial(self, context, news, out):
        """The resource exists, and its start failed: the CLI stores it with the error."""
        detail = any_pb2.Any()
        detail.Pack(
            provider_pb2.ErrorResourceInitFailed(reasons=["the program asks for a failed start"], inputs=struct(news), **out)
        )
        code = grpc.StatusCode.UNKNOWN
        text = "the program asks for a failed start"
        status = status_pb2.Status(code=code.value[0], message=text, details=[detail])
        context.set_trailing_metadata((("grpc-status-details-bin", status.SerializeToString()),))
        context.abort(code, text)

    def Read(self, request, context):
        if is_gone(request.urn):
            return provider_pb2.ReadResponse()
        inputs = request.inputs if len(request.inputs.fields) else request.properties
        news = fields(inputs)
        value = cloud().get(name_of(request.urn))
        if value is not None:
            news["value"] = value
        return provider_pb2.ReadResponse(
            id=request.id, properties=outputs(news), inputs=struct(news), refresh_before_update=bool(news.get("early"))
        )

    def Update(self, request, context):
        news = fields(request.news)
        if news.get("fail") and not request.preview:
            context.abort(grpc.StatusCode.UNKNOWN, "the program asks for a failure")
        if news.get("slow") and not request.preview:
            wait_for_kill(request.urn)
        return provider_pb2.UpdateResponse(
            properties=outputs(news), refresh_before_update=bool(news.get("early"))
        )

    def Delete(self, request, context):
        if fields(request.properties).get("failDelete") and not is_gone(request.urn):
            context.abort(grpc.StatusCode.UNKNOWN, "the program asks for a failure of the delete")
        return empty_pb2.Empty()

    def Cancel(self, request, context):
        return empty_pb2.Empty()

    def Attach(self, request, context):
        return empty_pb2.Empty()


def exit_with_parent(parent):
    """End this process when the CLI that started it is gone.

    A crash case stops the CLI with SIGKILL, so the CLI cannot stop its provider.
    """
    while os.getppid() == parent:
        time.sleep(1)
    os._exit(0)


def main():
    threading.Thread(target=exit_with_parent, args=(os.getppid(),), daemon=True).start()
    server = grpc.server(futures.ThreadPoolExecutor(max_workers=8))
    provider_pb2_grpc.add_ResourceProviderServicer_to_server(Provider(), server)
    port = server.add_insecure_port("127.0.0.1:0")
    server.start()
    sys.stdout.write(f"{port}\n")
    sys.stdout.flush()
    server.wait_for_termination()


if __name__ == "__main__":
    main()
