"""The bridge writes its own OSCAL JSON with the standard library.

trestle's ``oscal_dict()`` still decides aliases, omitted fields and the text
form of dates; these tests hold the bytes to what trestle would have written.
"""

from __future__ import annotations

import ast
import json
import pathlib
import socket

import grpc
import pytest
import trestle.core.base_model as trestle_base
import trestle.transforms.results as trestle_results
from atlas_oscal_bridge import oscal_pb2, oscal_pb2_grpc, serializer
from atlas_oscal_bridge.server import serve
from tests.test_serializer import _ssp_input, _ssp_input_with_vendor_claim
from trestle.oscal.catalog import Catalog
from trestle.oscal.component import ComponentDefinition
from trestle.oscal.profile import Profile

FIXTURES = pathlib.Path(__file__).parent / "fixtures"
PACKAGE = pathlib.Path(serializer.__file__).parent

SAMPLE_TEXT = 'Zoë — 監査 ✓ 🔒 "quoted" back\\slash <a&b>\n\t\u2028 \x01\x1f\x7f end'
SAMPLE_TITLE = "Zoë — 監査 ✓ 🔒 quoted <a&b>"


def _meta() -> oscal_pb2.Metadata:
    return oscal_pb2.Metadata(
        title=SAMPLE_TITLE, version="1.0", last_modified="2026-05-14T12:00:00.123456+02:00"
    )


def _assessment_input() -> oscal_pb2.AssessmentInput:
    return oscal_pb2.AssessmentInput(
        metadata=_meta(),
        audit_period_name=SAMPLE_TITLE,
        audit_notes=[
            oscal_pb2.AuditNote(
                id="note-1",
                body=SAMPLE_TEXT,
                author="auditor",
                scope_kind="control",
                scope_ref="ctrl-1",
                created_at="2026-04-01T09:30:00+00:00",
            )
        ],
    )


def _poam_input() -> oscal_pb2.PoamInput:
    return oscal_pb2.PoamInput(
        metadata=_meta(),
        items=[oscal_pb2.PoamItem(control_id="ctrl-1", title=SAMPLE_TITLE, due_date="2026-06-01")],
    )


def _ssp_sample() -> oscal_pb2.SspInput:
    pb = _ssp_input_with_vendor_claim()
    pb.system_description = SAMPLE_TEXT
    return pb


def _fixture_models():
    for name, key, cls in (
        ("catalog_minimal_valid.json", "catalog", Catalog),
        ("catalog_with_href.json", "catalog", Catalog),
        ("base_catalog.json", "catalog", Catalog),
        ("component_definition.json", "component-definition", ComponentDefinition),
        ("component_definition_external_href.json", "component-definition", ComponentDefinition),
        ("profile_baseline.json", "profile", Profile),
        ("profile_intermediate.json", "profile", Profile),
        ("profile_chained_entry.json", "profile", Profile),
    ):
        yield pytest.param(cls, key, name, id=name)


def _assert_same_output(model) -> None:
    ours = serializer._oscal_json(model)
    theirs = model.oscal_serialize_json_bytes()
    assert json.loads(ours) == json.loads(theirs)
    # Equal bytes also pins key order, raw UTF-8 and compact separators. The
    # download route re-compacts members, so any padding would change the
    # hash of a downloaded document.
    assert ours == theirs


@pytest.mark.parametrize(("cls", "key", "name"), _fixture_models())
def test_fixture_documents_match_trestle(cls, key, name):
    _assert_same_output(cls(**json.loads((FIXTURES / name).read_bytes())[key]))


@pytest.mark.parametrize(
    ("serialize", "build", "documents"),
    [
        (serializer.serialize_ssp, _ssp_sample, 1),
        (serializer.serialize_assessment, _assessment_input, 2),
        (serializer.serialize_poam, _poam_input, 1),
    ],
    ids=["ssp", "assessment", "poam"],
)
def test_exports_match_trestle(monkeypatch, serialize, build, documents):
    real = serializer._oscal_json
    seen = []

    def spy(model):
        out = real(model)
        seen.append((model, out))
        return out

    monkeypatch.setattr(serializer, "_oscal_json", spy)
    result = serialize(build())
    monkeypatch.setattr(serializer, "_oscal_json", real)

    outputs = list(result) if isinstance(result, tuple) else [result]
    assert outputs == [out for _, out in seen]
    assert len(seen) == documents
    for model, out in seen:
        _assert_same_output(model)
        assert "監査".encode() in out


class _Stub:
    def __init__(self, value):
        self.value = value

    def oscal_dict(self):
        return {"stub": {"value": self.value}}


@pytest.mark.parametrize("value", [float("nan"), float("inf"), float("-inf")])
def test_non_finite_number_is_refused(value):
    with pytest.raises(serializer.SerializeError, match="cannot be written as JSON"):
        serializer._oscal_json(_Stub(value))


def test_lone_surrogate_is_a_clear_error():
    with pytest.raises(serializer.SerializeError, match="not valid Unicode"):
        serializer._oscal_json(_Stub("a\ud800b"))


@pytest.mark.parametrize(
    ("rpc", "request_", "model"),
    [
        (
            "SerializeSSP",
            oscal_pb2.SerializeSSPRequest(input=_ssp_input()),
            serializer.SystemSecurityPlan,
        ),
        (
            "SerializeAssessment",
            oscal_pb2.SerializeAssessmentRequest(input=_assessment_input()),
            serializer.AssessmentResults,
        ),
        (
            "SerializePOAM",
            oscal_pb2.SerializePOAMRequest(input=_poam_input()),
            serializer.PlanOfActionAndMilestones,
        ),
    ],
)
def test_rpc_reports_unwritable_text_as_invalid_argument(monkeypatch, rpc, request_, model):
    monkeypatch.setattr(model, "oscal_dict", lambda self: {"stub": "a\ud800b"})
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        address = f"127.0.0.1:{sock.getsockname()[1]}"
    server = serve(address, max_workers=2)
    try:
        with grpc.insecure_channel(address) as channel:
            stub = oscal_pb2_grpc.OscalBridgeServiceStub(channel)
            with pytest.raises(grpc.RpcError) as caught:
                getattr(stub, rpc)(request_, timeout=30)
    finally:
        server.stop(grace=None).wait()
    assert caught.value.code() == grpc.StatusCode.INVALID_ARGUMENT
    assert "not valid Unicode" in caught.value.details()


def _unwritable_document():
    value = "sample-marker"
    for _ in range(100_000):
        value = [value]
    return {"stub": value}


def test_unwritable_document_is_a_clean_rpc_error(monkeypatch):
    monkeypatch.setattr(
        serializer.SystemSecurityPlan, "oscal_dict", lambda self: _unwritable_document()
    )
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        address = f"127.0.0.1:{sock.getsockname()[1]}"
    server = serve(address, max_workers=2)
    try:
        with grpc.insecure_channel(address) as channel:
            stub = oscal_pb2_grpc.OscalBridgeServiceStub(channel)
            with pytest.raises(grpc.RpcError) as caught:
                stub.SerializeSSP(oscal_pb2.SerializeSSPRequest(input=_ssp_input()), timeout=30)
    finally:
        server.stop(grace=None).wait()
    assert caught.value.code() == grpc.StatusCode.INTERNAL
    assert "sample-marker" not in caught.value.details()


def test_unwritable_document_fails_round_trip_cleanly(monkeypatch):
    document = serializer.serialize_ssp(_ssp_input())
    monkeypatch.setattr(
        serializer.SystemSecurityPlan, "oscal_dict", lambda self: _unwritable_document()
    )
    valid, errors = serializer.round_trip_validate("system-security-plan", document)
    assert not valid
    assert len(errors) == 1
    assert "sample-marker" not in errors[0]


_BANNED_ATTRIBUTES = {
    "oscal_serialize_json",
    "oscal_serialize_json_bytes",
    "oscal_write",
    "copy_to",
    "copy_from",
    "save_top_level_model",
    "to_json",
}
# trestle.transforms holds a second serializer in its results module, which
# other modules of that package import.
_BANNED_MODULES = ("orjson", "trestle.transforms")


def _banned_uses(source: str) -> list[str]:
    found = []
    for node in ast.walk(ast.parse(source)):
        if isinstance(node, ast.Attribute) and node.attr in _BANNED_ATTRIBUTES:
            found.append(f"{node.lineno} .{node.attr}")
        names = []
        if isinstance(node, ast.Import):
            names = [a.name for a in node.names]
        elif isinstance(node, ast.ImportFrom):
            names = [f"{node.module}.{a.name}" for a in node.names]
        for name in names:
            if any(name == m or name.startswith(f"{m}.") for m in _BANNED_MODULES):
                found.append(f"{node.lineno} imports {name}")
    return found


@pytest.mark.parametrize(
    "source",
    [
        "model.oscal_serialize_json_bytes()",
        "ModelUtils.save_top_level_model(model, root, name, kind)",
        "element.to_json()",
        "import orjson",
        "from orjson import dumps",
        "import trestle.transforms.results",
        "from trestle.transforms.results import Results",
        "from trestle.transforms import results",
        "from trestle import transforms",
    ],
)
def test_source_guard_rejects(source):
    assert _banned_uses(source)


def test_bridge_code_never_calls_trestle_serializer():
    sources = [*PACKAGE.rglob("*.py"), *(PACKAGE.parent / "scripts").rglob("*.py")]
    offenders = [
        f"{path.name}:{use}"
        for path in sources
        for use in _banned_uses(path.read_text(encoding="utf-8"))
    ]
    assert not offenders, offenders


class _Unused:
    def __getattr__(self, name):
        raise AssertionError(f"trestle's compact serializer was reached: {name}")


def test_no_bridge_operation_reaches_trestle_serializer(monkeypatch):
    """Covers calls made inside trestle too, such as profile resolution."""
    reached = []

    class Recorder(_Unused):
        def __getattr__(self, name):
            reached.append(name)
            return super().__getattr__(name)

    for module in (trestle_base, trestle_results):
        monkeypatch.setattr(module, "orjson", Recorder())

    def read(name):
        return (FIXTURES / name).read_bytes()

    class Supplied:
        def __init__(self, name):
            self.oscal_json = read(name)

    ssp = serializer.serialize_ssp(_ssp_sample())
    serializer.serialize_assessment(_assessment_input())
    serializer.serialize_poam(_poam_input())
    assert serializer.round_trip_validate("system-security-plan", ssp) == (True, [])
    assert serializer.import_catalog(read("catalog_minimal_valid.json")).valid
    assert serializer.import_component_definition(read("component_definition.json")).valid
    for profile, profiles in (
        ("profile_baseline.json", []),
        ("profile_chained_entry.json", [Supplied("profile_intermediate.json")]),
    ):
        result = serializer.import_profile(
            read(profile), [Supplied("base_catalog.json")], profiles=profiles
        )
        assert result.valid, result.errors
    assert not reached, reached
