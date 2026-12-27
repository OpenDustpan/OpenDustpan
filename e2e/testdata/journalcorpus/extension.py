"""The program of the extension case: a resource of a package that extends corpus."""

import pulumi
from pulumi.runtime import settings
from pulumi.runtime.proto import resource_pb2


async def extension():
    answer = settings.get_monitor().RegisterPackage(
        resource_pb2.RegisterPackageRequest(
            name="corpus",
            version="1.0.0",
            extension=resource_pb2.Parameterization(name="corpus-ext", version="1.0.0", value=b"a made-up value"),
        )
    )
    return answer.ref


class Thing(pulumi.CustomResource):
    def __init__(self, name, props):
        super().__init__("corpus:index:Thing", name, props, None, package_ref=extension())


Thing("a", {"value": "one"})
