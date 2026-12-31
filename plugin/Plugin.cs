using MediaBrowser.Common.Api;
using MediaBrowser.Common.Configuration;
using MediaBrowser.Common.Plugins;
using MediaBrowser.Model.Plugins;
using MediaBrowser.Model.Serialization;
using Microsoft.AspNetCore.Authorization;
using Microsoft.AspNetCore.Mvc;
using System.Text.Json;

namespace AdaptiveGateway;

public sealed class Configuration : BasePluginConfiguration { }

public sealed class Plugin(IApplicationPaths paths, IXmlSerializer serializer)
    : BasePlugin<Configuration>(paths, serializer), IHasWebPages
{
    public override string Name => "Adaptive Gateway";
    public override Guid Id => Guid.Parse("613bd916-2495-4912-b8eb-d60c646b7d47");
    public IEnumerable<PluginPageInfo> GetPages() =>
        [new PluginPageInfo { Name = "AdaptiveGateway", EmbeddedResourcePath = "AdaptiveGateway.dashboard.html" }];
}

public sealed record Policy
{
    public bool Enabled { get; init; } = true;
    public int ColdKbps { get; init; } = 2500;
    public bool Probe { get; init; } = true;
    public string[] Clients { get; init; } = [];
    public string[] Users { get; init; } = [];
    public string[] Devices { get; init; } = [];
}

public sealed record StreamInfo(int Number, int VideoKbps, int LeadSeconds, int AgeSeconds, bool Paused, bool Trial);
public sealed record Snapshot(long Updated, bool PolicyValid, bool Enabled, double Cpu, StreamInfo[] Streams);

[ApiController]
[Route("AdaptiveGateway")]
[Authorize(Policy = Policies.RequiresElevation)]
public sealed class GatewayController : ControllerBase
{
    private static readonly JsonSerializerOptions Json = new(JsonSerializerDefaults.Web);
    private static string? SharedDirectory()
    {
        var path = Environment.GetEnvironmentVariable("JAG_STATE_DIR");
        return path != null && Path.IsPathFullyQualified(path) && Directory.Exists(path) ? path : null;
    }

    private static T? Read<T>(string root, string name) where T : class
    {
        var file = new FileInfo(Path.Combine(root, name));
        if (!file.Exists) return null;
        if (file.Length > 262144) throw new IOException();
        // Allow the gateway to atomically refresh status while the page is open.
        using var input = new FileStream(file.FullName, FileMode.Open, FileAccess.Read, FileShare.Read | FileShare.Delete);
        return JsonSerializer.Deserialize<T>(input, Json);
    }

    [HttpGet]
    public IActionResult Get()
    {
        var root = SharedDirectory();
        if (root == null) return BadRequest("Set JAG_STATE_DIR to the shared gateway directory.");
        try
        {
            return Ok(new { Policy = Read<Policy>(root, "policy.json") ?? new Policy(), Status = Read<Snapshot>(root, "status.json") });
        }
        catch (Exception e) when (e is IOException or UnauthorizedAccessException or JsonException)
        {
            return Problem("Cannot read gateway files. Check permissions and JSON.");
        }
    }

    [HttpPost("Policy")]
    public IActionResult Save([FromBody] Policy policy)
    {
        var root = SharedDirectory();
        if (root == null) return BadRequest("Missing shared directory.");
        if (policy.ColdKbps is not (1250 or 2500 or 3500) ||
            new[] {policy.Users, policy.Devices, policy.Clients}.Any(list =>
                list == null || list.Length > 100 || list.Any(v => string.IsNullOrWhiteSpace(v) || v.Length > 128)))
            return BadRequest("Invalid policy.");

        var tmp = Path.Combine(root, Guid.NewGuid().ToString("N") + ".tmp");
        try
        {
            System.IO.File.WriteAllText(tmp, JsonSerializer.Serialize(policy, Json));
            System.IO.File.Move(tmp, Path.Combine(root,"policy.json"), true);
            return NoContent();
        }
        catch (Exception e) when (e is IOException or UnauthorizedAccessException)
        {
            return Problem("Cannot write gateway policy. Check directory permissions.");
        }
    }
}
