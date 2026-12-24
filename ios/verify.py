#!/usr/bin/env python3
"""Build, test and inspect the actual iOS products on a dedicated Simulator."""

import argparse
import json
import os
from pathlib import Path
import plistlib
import subprocess
import tempfile
import uuid

ROOT = Path(__file__).resolve().parents[1]
SIM = ["xcrun", "simctl"]
XCODE = ["xcodebuild", "-project", "ios/Jigsmith.xcodeproj", "-scheme", "Jigsmith"]
QA = "Jigsmith QA "


def run(*args):
    subprocess.run(args, cwd=ROOT, check=True)


def output(*args):
    return subprocess.check_output(args, cwd=ROOT, text=True).strip()


def check(condition, message):
    if not condition:
        raise SystemExit(message)


def destination(udid, family, version):
    inventory = json.loads(output(*SIM, "list", "-j"))
    runtimes = sorted(
        (r for r in inventory["runtimes"] if r["identifier"].startswith("com.apple.CoreSimulator.SimRuntime.iOS-")
         and r["isAvailable"] and int(r["version"].split(".")[0]) >= 17
         and (not version or r["version"] == version)),
        # Prefer the complete runtime over a device-specific copy of the
        # same release, which may not contain the compact test destination.
        key=lambda r: (tuple(map(int, r["version"].split("."))), len(r["supportedDeviceTypes"])),
        reverse=True,
    )
    for runtime in runtimes:
        identifier = runtime["identifier"]
        print("iOS", runtime["version"], identifier, flush=True)
        if udid:
            for device in inventory["devices"].get(identifier, []):
                if device["udid"] == udid and device["isAvailable"]:
                    check(device["name"].startswith(QA), "Refusing a device outside the Jigsmith QA namespace")
                    return udid
        else:
            # A device-specific runtime can lack support for the chosen type.
            types = [t for t in runtime["supportedDeviceTypes"] if t["name"].startswith(family)]
            if types:
                # Prefer compact displays for overflow and accessibility checks.
                preferred = ("iPhone SE (3rd generation)", "iPad mini (5th generation)", "iPad mini (6th generation)")
                by_name = {t["name"]: t for t in types}
                chosen = next((by_name[model] for model in preferred if model in by_name), types[0])
                print("Device type", chosen["name"], flush=True)
                name = QA + family + " " + uuid.uuid4().hex[:8]
                return output(*SIM, "create", name, chosen["identifier"], identifier)
    raise SystemExit("No matching available iOS runtime and dedicated device. See xcrun simctl list.")


def product(bundle):
    info = plistlib.loads((bundle / "Info.plist").read_bytes())
    check(info["MinimumOSVersion"] == "17.0" and set(info["UIDeviceFamily"]) == {1, 2},
          f"Wrong OS or device family in {bundle}")
    manifest = plistlib.loads((bundle / "PrivacyInfo.xcprivacy").read_bytes())
    check(manifest["NSPrivacyTracking"] is False and not manifest["NSPrivacyTrackingDomains"],
          f"Unexpected tracking declaration in {bundle}")
    disclosure = manifest["NSPrivacyCollectedDataTypes"]
    check({d["NSPrivacyCollectedDataType"] for d in disclosure} ==
          {"NSPrivacyCollectedDataType" + name for name in
           ["UserID", "DeviceID", "OtherUserContent", "ProductInteraction"]},
          f"Review data categories in {bundle}")
    for item in disclosure:
        check(item["NSPrivacyCollectedDataTypeLinked"] and not item["NSPrivacyCollectedDataTypeTracking"]
              and item["NSPrivacyCollectedDataTypePurposes"] == ["NSPrivacyCollectedDataTypePurposeAppFunctionality"],
              f"Review data use in {bundle}")
    check((bundle / "es.lproj/Localizable.strings").is_file(), f"Missing Spanish catalog in {bundle}")
    meta = json.loads((bundle / "Metadata.appintents/extract.actionsdata").read_bytes())
    check("ApprovedWidget" in meta["entities"] and "WidgetSelection" in meta["actions"],
          f"Missing configuration metadata in {bundle}")
    for intent in ["AddWidgetValue", "SetWidgetFlag", "RecordWidgetEvent"]:
        action = meta["actions"][intent]
        check(not action["isDiscoverable"] and not action["openAppWhenRun"]
              and action["isAuthPolExplicit"] and action["authenticationPolicy"] == 2,
              f"Check authentication and visibility of {intent} in {bundle}")
    return info


def simulator_entitlements(executable):
    # segedit reads one Mach-O slice. Release builds can include both Intel
    # and Apple silicon. Inspect copies and install the original product.
    architectures = output("xcrun", "lipo", "-archs", executable).split()
    check(architectures, f"No Simulator architecture in {executable}")
    with tempfile.TemporaryDirectory() as folder:
        for arch in architectures:
            binary = executable
            if len(architectures) > 1:
                binary = Path(folder) / arch
                run("xcrun", "lipo", "-thin", arch, executable, "-output", binary)
            target = Path(folder) / (arch + ".plist")
            run("xcrun", "segedit", binary, "-extract", "__TEXT", "__entitlements", target)
            yield arch, plistlib.loads(target.read_bytes().rstrip(b"\0"))


def inspect(app, simulator):
    extension = app / "PlugIns/JigsmithWidgets.appex"
    foreground, widget = product(app), product(extension)
    website = "JigsmithWebsiteURL"
    source = plistlib.loads((ROOT / "ios/Config/App.plist").read_bytes())
    check(foreground.get(website) == source.get(website) and website not in widget,
          "The sign-in website must match the build configuration and belong only to the app")
    bundle_id = foreground["CFBundleIdentifier"]
    check(widget["CFBundleIdentifier"] == bundle_id + ".Widgets", "Unexpected extension ID")
    check(widget["NSExtension"]["NSExtensionPointIdentifier"] == "com.apple.widgetkit-extension",
          "Expected an embedded WidgetKit extension")
    for key in ["JigsmithAppGroup", "JigsmithWidgetKeychain"]:
        check(foreground[key] and foreground[key] == widget[key], "Sharing settings differ for " + key)
    # The widget inherits the app's Local Network permission. A local
    # server is valid even though Simulator does not enforce this prompt.
    reason = "NSLocalNetworkUsageDescription"
    spanish = plistlib.loads((app / "es.lproj/InfoPlist.strings").read_bytes())
    check(foreground.get(reason) and spanish.get(reason) and spanish[reason] != foreground[reason]
          and reason not in widget, "Missing or misplaced local network purpose")
    if simulator:
        # Simulator uses Mach-O entitlements. Its ad hoc signature can be empty.
        for bundle, info in [(app, foreground), (extension, widget)]:
            for arch, entitlements in simulator_entitlements(bundle / info["CFBundleExecutable"]):
                check(entitlements["com.apple.security.application-groups"] == [info["JigsmithAppGroup"]],
                      f"Unexpected App Group in {bundle.name} ({arch})")
                groups = [info["JigsmithWidgetKeychain"]]
                if bundle == app:
                    groups.insert(0, entitlements["application-identifier"])
                check(entitlements["keychain-access-groups"] == groups,
                      f"Unexpected Keychain groups in {bundle.name} ({arch})")
    print("Checked", app, "including Simulator entitlements" if simulator else "(unsigned)", flush=True)
    return bundle_id


def verify(args, udid, evidence):
    print("Dedicated UDID", udid, flush=True)
    run(*SIM, "bootstatus", udid, "-b")
    build = [*XCODE, "-destination", "platform=iOS Simulator,id=" + udid,
             "-derivedDataPath", evidence / "DerivedData", "-parallel-testing-enabled", "NO",
             "SWIFT_TREAT_WARNINGS_AS_ERRORS=YES"]
    run(*build, "build")
    run(*build, "test", "-resultBundlePath", evidence / "Tests.xcresult")
    products = evidence / "DerivedData/Build/Products"
    app = products / "Debug-iphonesimulator/Jigsmith.app"
    bundle = inspect(app, simulator=True)
    if args.release_simulator:
        run(*build, "-configuration", "Release", "build")
        app = products / "Release-iphonesimulator/Jigsmith.app"
        check(inspect(app, simulator=True) == bundle, "Bundle ID changed in Release")
        check(not list(app.rglob("*.xctest")), "Release contains a test bundle")
    run(*SIM, "install", udid, app)
    if args.archive:
        archive = evidence / "Jigsmith.xcarchive"
        run(*XCODE, "-configuration", "Release", "-destination", "generic/platform=iOS",
            "-derivedDataPath", evidence / "DerivedData", "-archivePath", archive,
            "CODE_SIGNING_ALLOWED=NO", "SWIFT_TREAT_WARNINGS_AS_ERRORS=YES", "archive")
        inspect(archive / "Products/Applications/Jigsmith.app", simulator=False)
    if args.driver:
        run(args.driver, "open", bundle, "--relaunch")
        input("Complete the installed journey and return to the Home Screen, then press Return. ")
        run(args.driver, "open", "com.apple.springboard")
        run(args.driver, "screenshot", evidence / "home.png")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    choice = parser.add_mutually_exclusive_group(required=True)
    choice.add_argument("--udid", help="UDID of an existing device named Jigsmith QA …")
    choice.add_argument("--create", choices=["iPhone", "iPad"], help="Create a fresh dedicated simulator")
    parser.add_argument("--runtime", help="Require an installed iOS version, for example 26.0")
    parser.add_argument("--temporary", action="store_true", help="Delete only the simulator created by this run")
    parser.add_argument("--release-simulator", action="store_true",
                        help="After the Debug tests, inspect and install a Release Simulator build")
    parser.add_argument("--archive", action="store_true", help="Also check an unsigned Release device archive")
    parser.add_argument("--driver", type=Path, help="Interactive capture with the agent-device executable bound to --udid")
    parser.add_argument("--evidence", type=Path, help="New directory outside the checkout")
    args = parser.parse_args()
    check(not args.temporary or args.create, "--temporary requires --create")
    check(not args.driver or args.udid, "--driver requires an existing dedicated --udid")
    os.umask(0o077)
    if args.evidence:
        evidence = args.evidence.resolve()
        check(ROOT not in evidence.parents and ROOT != evidence, "Choose an external evidence directory")
        evidence.mkdir(parents=True, exist_ok=False)
    else:
        evidence = Path(tempfile.mkdtemp(prefix="jigsmith-ios-proof-"))
    print("Evidence", evidence, flush=True)
    run("xcodebuild", "-version")
    run("xcodebuild", "-list", "-project", "ios/Jigsmith.xcodeproj")
    udid = destination(args.udid, args.create, args.runtime)
    try:
        verify(args, udid, evidence)
    finally:
        if args.temporary:
            run(*SIM, "delete", udid)


if __name__ == "__main__":
    main()
