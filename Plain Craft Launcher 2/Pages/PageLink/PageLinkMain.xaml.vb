Option Strict On

Imports System.Globalization
Imports System.Text.RegularExpressions

Public Class PageLinkMain

    Private Const BuiltinServer As String = "wss://pcl2.yeranshuanghua.top/ws"
    Private Const ServerSetting As String = "LinkDirectDefaultServer"
    Private IsServerInitialized As Boolean

    '整个启动器只有一个联机会话。切换页面不终止它，退出按钮和主窗口关闭共用 TryExit。
    Private ActiveHelper As Process
    Private IsHosting As Boolean
    Private IsStopping As Boolean
    Private ReadOnly Routes As New Dictionary(Of String, String)
    Private ReadOnly Playing As New HashSet(Of String)

    Private Sub ShowNotice(message As String)
        LabNotice.Text = message
        LabNotice.Visibility = If(String.IsNullOrEmpty(message), Visibility.Collapsed, Visibility.Visible)
    End Sub

    Private Sub InitializeServer() Handles Me.Loaded
        '切换页面时保留未保存的临时地址；重开启动器才重新读取默认值。
        If IsServerInitialized Then Return
        TextServer.Text = If(ServerAddress(Settings.Get(Of String)(ServerSetting)), BuiltinServer)
        LabBuiltinServer.Text = "内置服务器：" & BuiltinServer
        IsServerInitialized = True
    End Sub

    Private Sub SaveDefaultServer() Handles BtnSaveServer.Click
        Dim endpoint = ServerAddress(TextServer.Text)
        If endpoint Is Nothing Then
            ShowNotice("请输入有效的域名或 WSS 地址，再保存为默认。")
            Return
        End If
        Settings.Set(ServerSetting, If(endpoint = BuiltinServer, "", endpoint))
        TextServer.Text = endpoint
        ShowNotice("已设为默认。下次打开启动器会自动填入。")
    End Sub

    Private Sub ResetDefaultServer() Handles BtnResetServer.Click
        Settings.Reset(ServerSetting)
        TextServer.Text = BuiltinServer
        ShowNotice("已恢复内置默认服务器。")
    End Sub

    Private Sub CreateRoom() Handles BtnHost.Click
        StartSession(True)
    End Sub

    Private Sub JoinRoom() Handles BtnJoin.Click
        StartSession(False)
    End Sub

    Private Sub CopyShare() Handles BtnCopy.Click
        If Not String.IsNullOrEmpty(TextShare.Text) Then ClipboardSet(TextShare.Text)
    End Sub

    Private Shared Function ServerAddress(raw As String) As String
        Dim value = If(raw, "").Trim()
        If value.Length = 0 OrElse value.Length > 512 OrElse Regex.IsMatch(value, "[\s\x00-\x1F\x7F""\\?#@]") Then Return Nothing
        If Not value.Contains("://") Then value = "wss://" & value
        Dim endpoint As Uri = Nothing
        If Not Uri.TryCreate(value, UriKind.Absolute, endpoint) Then Return Nothing
        If String.IsNullOrEmpty(endpoint.Host) OrElse endpoint.UserInfo <> "" OrElse
           endpoint.Query <> "" OrElse endpoint.Fragment <> "" OrElse
           (endpoint.AbsolutePath <> "/ws" AndAlso endpoint.AbsolutePath <> "/") Then Return Nothing
        '只允许本机调试使用明文，公网地址始终使用 TLS。
        If endpoint.Scheme <> "wss" AndAlso
           Not (endpoint.Scheme = "ws" AndAlso (endpoint.Host = "127.0.0.1" OrElse endpoint.Host = "[::1]")) Then Return Nothing
        If endpoint.AbsoluteUri.Contains("""") OrElse endpoint.AbsoluteUri.Contains("\") Then Return Nothing
        Dim normalized = endpoint.GetLeftPart(UriPartial.Authority) & "/ws"
        Return If(normalized.Length <= 512, normalized, Nothing)
    End Function

    Private Async Sub StartSession(host As Boolean)
        If ActiveHelper IsNot Nothing Then Return
        Dim folder = AppDomain.CurrentDomain.BaseDirectory
        Dim executable = System.IO.Path.Combine(folder, "pcl-online.exe")
        If Not Environment.Is64BitOperatingSystem OrElse Not System.IO.File.Exists(executable) Then
            ShowNotice("请使用 64 位 Windows，并将同版本的 pcl-online.exe 与启动器放在同一目录。")
            Return
        End If
        Dim endpoint = ServerAddress(TextServer.Text)
        If endpoint Is Nothing Then
            ShowNotice("请输入域名或完整的 WSS 地址，不要附带密码或查询参数。")
            Return
        End If
        Dim port As Integer
        Dim invite = TextInvite.Text.Trim().ToUpperInvariant()
        If host Then
            If Not Integer.TryParse(TextPort.Text.Trim(), NumberStyles.None, CultureInfo.InvariantCulture, port) OrElse
               port < 1 OrElse port > 65535 Then
                ShowNotice("只填写游戏显示的端口号（1 至 65535），不填 IP 地址。")
                Return
            End If
        ElseIf Not Regex.IsMatch(invite, "\A[A-Z2-7]{16}\z") Then
            ShowNotice("请输入完整的 16 位邀请码，包含字母 A 至 Z 和数字 2 至 7。")
            Return
        End If

        '只运行启动器旁的独立程序；不走命令解释器，不把邀请码放进进程参数或日志。
        Dim arguments = If(host, "host", "join") & " --server """ & endpoint & """ " &
                        If(host, "--port " & port.ToString(CultureInfo.InvariantCulture), "--invite-stdin")
        Using helper As New Process()
            Try
                helper.StartInfo = New ProcessStartInfo With {
                    .FileName = executable, .WorkingDirectory = folder, .Arguments = arguments,
                    .CreateNoWindow = True, .UseShellExecute = False,
                    .RedirectStandardInput = True, .RedirectStandardOutput = True,
                    .StandardOutputEncoding = New UTF8Encoding(False)
                }
                If Not helper.Start() Then Throw New InvalidOperationException()
                ActiveHelper = helper
                IsHosting = host
                IsStopping = False
                ShowNotice("")
                TextInvite.Clear()
                PanSetup.Visibility = Visibility.Collapsed
                PanSession.Visibility = Visibility.Visible
                LabSession.Text = If(host, "正在创建房间……", "正在与房主建立直连……")
                LabCurrentServer.Text = "本次房间服务：" & endpoint
                LabHelp.Text = If(host, "正在联系房间服务。", "如网络不支持直连，本次加入会失败，不会使用中继。")
                LabSignal.Text = ""
                LabPeers.Text = ""
                BtnStop.IsEnabled = True
                BtnStop.Text = If(host, "关闭房间", "退出联机")
                If Not host Then
                    '不依赖 Windows 控制台代码页。邀请码及换行仅使用 ASCII，不带 BOM。
                    Dim payload = Encoding.ASCII.GetBytes(invite & vbLf)
                    helper.StandardInput.BaseStream.Write(payload, 0, payload.Length)
                    helper.StandardInput.BaseStream.Flush()
                End If

                '异步读取，回到 WPF 线程更新页面；不要把原始事件或异常信息写入日志。
                Do
                    Dim line = Await helper.StandardOutput.ReadLineAsync()
                    If line Is Nothing Then Exit Do
                    If Not IsStopping Then HandleEvent(JObject.Parse(line))
                Loop
                If Not IsStopping AndAlso LabNotice.Text = "" Then ShowNotice("联机已结束。如需重新连接，请重新建房或加入。")
            Catch ex As Exception
                If Not IsStopping Then ShowNotice("无法启动或读取联机模块，请检查 pcl-online.exe 是否与启动器版本匹配。")
            Finally
                If ActiveHelper Is helper Then
                    KillIfRunning(helper)
                    ActiveHelper = Nothing
                    IsStopping = False
                    Routes.Clear()
                    Playing.Clear()
                    SetShare("")
                    PanSession.Visibility = Visibility.Collapsed
                    PanSetup.Visibility = Visibility.Visible
                End If
            End Try
        End Using
    End Sub

    Private Sub SetShare(value As String)
        TextShare.Text = value
        BtnCopy.Text = If(IsHosting, "复制邀请码", "复制地址")
        PanShare.Visibility = If(value = "", Visibility.Collapsed, Visibility.Visible)
    End Sub

    Private Sub HandleEvent(data As JObject)
        Dim peerId As String = CStr(data("peer"))
        Select Case CStr(data("type"))
            Case "room"
                Dim invite = CStr(data("invite"))
                If Not IsHosting OrElse Not Regex.IsMatch(invite, "\A[A-Z2-7]{16}\z") Then Throw New InvalidDataException()
                LabSession.Text = "房间已创建"
                LabHelp.Text = "请把邀请码和房间服务地址发给好友。保持世界开放，关闭房间会断开所有好友。"
                SetShare(invite)
                RefreshPeers()
            Case "listen"
                Dim address = CStr(data("address"))
                If IsHosting OrElse Not Regex.IsMatch(address, "\A127\.0\.0\.1:[0-9]{1,5}\z") Then Throw New InvalidDataException()
                LabSession.Text = "已直连房主 · 等待游戏接入"
                LabHelp.Text = "请在 105 秒内进入「多人游戏 → 直接连接」，粘贴上方地址。仅限使用一次，不要添加到服务器列表。"
                SetShare(address)
            Case "connected"
                Routes(peerId) = CStr(data("route"))
                RefreshPeers()
            Case "playing"
                Playing.Add(peerId)
                If Not IsHosting Then
                    SetShare("")
                    LabSession.Text = "游戏连接已接入"
                    LabHelp.Text = "请在游戏中确认是否成功进入世界。断开后需重新加入房间。"
                End If
                RefreshPeers()
            Case "disconnected"
                Playing.Remove(peerId)
                Routes.Remove(peerId)
                RefreshPeers()
            Case "signal_lost"
                If IsHosting Then
                    SetShare("")
                    LabSession.Text = "暂停接收新好友"
                    LabHelp.Text = "如需邀请新好友，请在本局结束后重新建房。"
                End If
                LabSignal.Text = "房间服务连接已断开或已过期，不会主动断开现有直连。"
            Case "error"
                Select Case CStr(data("code"))
                    Case "invalid_invite", "invite"
                        ShowNotice("邀请码无效或已过期，请与房主确认房间服务地址和邀请码。")
                    Case "room_full"
                        ShowNotice("房间已满，请稍后重试。")
                    Case "busy"
                        ShowNotice("房间服务繁忙，请稍后重试。")
                    Case "signal_connect", "endpoint"
                        ShowNotice("无法连接房间服务，请检查服务地址、网络和证书。")
                    Case "lan_port"
                        ShowNotice("无法连接本机游戏，请确认世界已对局域网开放且端口正确。")
                    Case "direct_failed"
                        ShowNotice(If(IsHosting, "一位好友未能与你直连，其他连接不受影响。", "无法直接连接房主，请尝试更换网络或房主。"))
                    Case "local_listen"
                        ShowNotice("无法建立本机监听端口，请关闭房间后重试。")
                    Case "game_timeout", "game_closed"
                        ShowNotice("游戏接入超时或连接已断开，请重新加入。")
                    Case Else
                        ShowNotice("联机失败，请检查双方的联机模块版本是否一致。")
                End Select
        End Select
    End Sub

    Private Sub RefreshPeers()
        If Not IsHosting Then
            LabPeers.Text = String.Join(vbLf, Routes.Values)
            Return
        End If
        Dim lines As New List(Of String) From {"当前直连：" & Routes.Count.ToString() & " 位好友"}
        For Each pair In Routes
            Dim state = If(Playing.Contains(pair.Key), "游戏已接入", "等待游戏接入")
            lines.Add(Microsoft.VisualBasic.Strings.Left(pair.Key, 6) & "  ·  " & state & "  ·  " & pair.Value)
        Next
        LabPeers.Text = String.Join(vbLf, lines)
    End Sub

    Private Sub StopSession() Handles BtnStop.Click
        TryExit(False, False)
    End Sub

    '返回 True 表示用户取消了主窗口关闭。
    Public Function TryExit(Silent As Boolean, Closing As Boolean) As Boolean
        Dim helper = ActiveHelper
        If helper Is Nothing OrElse IsStopping Then Return False
        If Not Silent AndAlso (IsHosting OrElse Closing) Then
            Dim message = If(IsHosting, "关闭房间会断开所有好友，确定关闭吗？", "关闭启动器将中断本次联机，确定退出吗？")
            If MyMsgBox(message, "退出联机", "确定", "取消", IsWarn:=True) <> 1 Then Return True
        End If
        If ActiveHelper IsNot helper Then Return False
        IsStopping = True
        BtnStop.IsEnabled = False
        SetShare("")
        ShowNotice("")
        LabSession.Text = "正在断开……"
        '主程序退出后管道也会自动关闭；模块收到 EOF 即取消当前会话。
        Try
            helper.StandardInput.Close()
        Catch ex As Exception
            KillIfRunning(helper)
        End Try
        If Closing Then
            KillIfRunning(helper)
        Else
            EnforceStop(helper)
        End If
        Return False
    End Function

    Private Async Sub EnforceStop(helper As Process)
        Await System.Threading.Tasks.Task.Delay(2000)
        If ActiveHelper Is helper Then KillIfRunning(helper)
    End Sub

    Private Shared Sub KillIfRunning(helper As Process)
        Try
            If Not helper.HasExited Then helper.Kill()
        Catch ex As InvalidOperationException
            '模块刚刚退出。
        Catch ex As System.ComponentModel.Win32Exception
            '系统可能已先行回收进程。
        End Try
    End Sub

End Class
