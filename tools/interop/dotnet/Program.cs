using Microsoft.Extensions.Logging.Abstractions;
using Microsoft.Extensions.Options;
using Nacos.V2;
using Nacos.V2.Config;
using Nacos.V2.Security;
using System.Net;
using System.Text.RegularExpressions;

static void Check(bool ok, string step)
{
    if (!ok) throw new InvalidOperationException(step);
    Console.WriteLine($"OK {step}");
}

try
{
    Check(typeof(INacosConfigService).IsAssignableFrom(typeof(NacosConfigService)), "load");
    if (args.Contains("--check")) return 0;

    var addr = Environment.GetEnvironmentVariable("NACOS_ADDR") ?? "";
    var port = Regex.Match(addr, @"\A127\.0\.0\.1:([1-9][0-9]{0,4})\z");
    var options = new NacosSdkOptions {
        ServerAddresses = [$"http://{addr}"],
        Namespace = Environment.GetEnvironmentVariable("NACOS_NAMESPACE"),
        UserName = Environment.GetEnvironmentVariable("NACOS_USERNAME"),
        Password = Environment.GetEnvironmentVariable("NACOS_PASSWORD"),
        ConfigUseRpc = !args.Contains("--http"),
        DefaultTimeOut = 5000,
    };
    if (!port.Success || int.Parse(port.Groups[1].Value) > 64535 || options.Namespace != "sdk-test"
        || string.IsNullOrWhiteSpace(options.UserName) || string.IsNullOrWhiteSpace(options.Password))
        throw new ArgumentException("fixture");

    HttpClient.DefaultProxy = new WebProxy();
    Environment.SetEnvironmentVariable("JM.SNAPSHOT.PATH", Environment.CurrentDirectory);
    Environment.SetEnvironmentVariable("com.alibaba.nacos.client.local.ip", "127.0.0.1");
    const string group = "DEFAULT_GROUP";
    var key = $"interop-dotnet-{Guid.NewGuid():N}";
    Console.WriteLine($"DATA_ID {key}");
    // The service does its own login but doesn't surface a failed login to the caller.
    var auth = new SecurityProxy(options, NullLogger.Instance);
    Check(await auth.LoginAsync(options.ServerAddresses) && !string.IsNullOrEmpty(auth.GetAccessToken()), "login");
    var client = new NacosConfigService(NullLoggerFactory.Instance, Options.Create(options));
    try
    {
        Check(await client.PublishConfig(key, group, "first"), "publish");
        try
        {
            var listener = new Listener();
            Check(await client.GetConfigAndSignListener(key, group, 5000, listener) == "first", "read");
            try
            {
                Check(await client.PublishConfig(key, group, "second"), "update");
                Check(await listener.Changed.Task.WaitAsync(TimeSpan.FromSeconds(45)), "callback");
                Check(await client.GetConfig(key, group, 5000) == "second", "reread");
            }
            finally { await client.RemoveListener(key, group, listener); }
        }
        finally { Check(await client.RemoveConfig(key, group), "delete"); }
        Check(string.IsNullOrEmpty(await client.GetConfig(key, group, 5000)), "absent");
    }
    finally { await client.ShutDown(); }
    return 0;
}
catch (Exception error)
{
    Console.WriteLine($"FAIL {error.GetType().Name}");
    return 1;
}

sealed class Listener : IListener
{
    public readonly TaskCompletionSource<bool> Changed = new(TaskCreationOptions.RunContinuationsAsynchronously);
    public void ReceiveConfigInfo(string content)
    {
        if (content == "second") Changed.TrySetResult(true);
    }
}
